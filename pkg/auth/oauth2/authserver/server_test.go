package authserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ory/fosite"
	"github.com/ory/fosite/compose"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/geniusrabbit/blaze-api/pkg/auth/oauth2/serverprovider"
	"github.com/geniusrabbit/blaze-api/pkg/cache/dummy"
	"github.com/geniusrabbit/blaze-api/repository/authclient"
)

const (
	testResource = "https://mcp.example.com/mcp"
	testVerifier = "verifier-0123456789-0123456789-0123456789-0123456789"
	testState    = "state-0123456789"
)

type testEnv struct {
	t         *testing.T
	db        *gorm.DB
	provider  fosite.OAuth2Provider
	server    *Server
	handler   http.Handler
	documents *httptest.Server
	clientID  string // the metadata document client
	userID    uint64
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", strings.ReplaceAll(t.Name(), "/", "_"))),
		&gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&authclient.AuthClient{}, &authclient.AuthSession{}); err != nil {
		t.Fatal(err)
	}
	config := &fosite.Config{
		GlobalSecret:          []byte("authserver-test-global-secret-32"),
		AccessTokenLifespan:   time.Hour,
		RefreshTokenLifespan:  24 * time.Hour,
		AuthorizeCodeLifespan: 10 * time.Minute,
		EnforcePKCE:           true,
	}
	storage := serverprovider.NewDatabaseStorage(db, nil, dummy.New(), time.Hour)
	provider := serverprovider.NewProvider(config, storage, &compose.CommonStrategy{CoreStrategy: compose.NewOAuth2HMACStrategy(config)}, nil)

	env := &testEnv{t: t, db: db, provider: provider, userID: 7}
	env.documents = httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/client.json" {
			http.NotFound(writer, request)
			return
		}
		writer.Header().Set("Cache-Control", "max-age=600")
		writeJSON(writer, http.StatusOK, map[string]any{
			"client_id":                  env.clientID,
			"client_name":                "Test Assistant",
			"redirect_uris":              []string{"https://assistant.example.com/callback", "http://localhost/callback"},
			"grant_types":                []string{"authorization_code", "refresh_token"},
			"token_endpoint_auth_method": "none",
		})
	}))
	t.Cleanup(env.documents.Close)
	env.clientID = env.documents.URL + "/client.json"

	env.server, err = New(Options{
		Issuer:     "https://api.example.com",
		Provider:   provider,
		Storage:    storage,
		ConsentURL: "https://app.example.com/oauth/consent",
		Secret:     []byte("authserver-test-request-secret-32-bytes"),
		Resources:  []string{testResource},
		Identify: func(*http.Request) (uint64, uint64, bool) {
			return env.userID, 9, env.userID != 0
		},
		MetadataDocuments: MetadataDocumentOptions{HTTPClient: env.documents.Client()},
	})
	if err != nil {
		t.Fatal(err)
	}
	env.handler = env.server.Handler()
	return env
}

func (env *testEnv) do(method, target string, body string, contentType string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	recorder := httptest.NewRecorder()
	env.handler.ServeHTTP(recorder, request)
	return recorder
}

func challenge() string {
	sum := sha256.Sum256([]byte(testVerifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func authorizeQuery(clientID, redirectURI string, extra url.Values) url.Values {
	query := url.Values{
		"client_id":             {clientID},
		"response_type":         {"code"},
		"redirect_uri":          {redirectURI},
		"scope":                 {"read write"},
		"state":                 {testState},
		"code_challenge":        {challenge()},
		"code_challenge_method": {"S256"},
		"resource":              {testResource},
	}
	for key, values := range extra {
		query[key] = values
	}
	return query
}

// consent runs /authorize and returns the signed request.
func (env *testEnv) consent(query url.Values) string {
	env.t.Helper()
	response := env.do(http.MethodGet, "/oauth/authorize?"+query.Encode(), "", "")
	if response.Code != http.StatusFound {
		env.t.Fatalf("authorize: %d %s %s", response.Code, response.Header().Get("Location"), response.Body.String())
	}
	location, _ := url.Parse(response.Header().Get("Location"))
	if location.Host != "app.example.com" {
		env.t.Fatalf("authorize redirected to %s", location)
	}
	return location.Query().Get("request")
}

func (env *testEnv) decide(request string, approve bool) *httptest.ResponseRecorder {
	body, _ := json.Marshal(Decision{Request: request, Approve: approve})
	return env.do(http.MethodPost, "/oauth/authorize/decision", string(body), "application/json")
}

// approve returns the authorization code.
func (env *testEnv) approve(request string) url.Values {
	env.t.Helper()
	response := env.decide(request, true)
	if response.Code != http.StatusOK {
		env.t.Fatalf("decision: %d %s", response.Code, response.Body.String())
	}
	var result DecisionResult
	_ = json.Unmarshal(response.Body.Bytes(), &result)
	redirect, err := url.Parse(result.RedirectTo)
	if err != nil {
		env.t.Fatal(err)
	}
	return redirect.Query()
}

type tokenAnswer struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
	Error        string `json:"error"`
}

func (env *testEnv) token(form url.Values) (int, tokenAnswer) {
	response := env.do(http.MethodPost, "/oauth/token", form.Encode(), "application/x-www-form-urlencoded")
	var answer tokenAnswer
	_ = json.Unmarshal(response.Body.Bytes(), &answer)
	return response.Code, answer
}

func TestMetadata(t *testing.T) {
	env := newTestEnv(t)
	response := env.do(http.MethodGet, "/.well-known/oauth-authorization-server", "", "")
	if response.Code != http.StatusOK {
		t.Fatalf("metadata: %d", response.Code)
	}
	var metadata Metadata
	if err := json.Unmarshal(response.Body.Bytes(), &metadata); err != nil {
		t.Fatal(err)
	}
	switch {
	case metadata.Issuer != "https://api.example.com":
		t.Errorf("issuer %q", metadata.Issuer)
	case metadata.AuthorizationEndpoint != "https://api.example.com/oauth/authorize",
		metadata.TokenEndpoint != "https://api.example.com/oauth/token",
		metadata.RegistrationEndpoint != "https://api.example.com/oauth/register":
		t.Errorf("endpoints %+v", metadata)
	case !slices.Equal(metadata.CodeChallengeMethodsSupported, []string{"S256"}),
		!slices.Contains(metadata.TokenEndpointAuthMethodsSupported, "none"),
		!metadata.ClientIDMetadataDocumentSupported,
		!metadata.AuthorizationResponseIssParameterSupported,
		!slices.Contains(metadata.ScopesSupported, ScopeOfflineAccess):
		t.Errorf("capabilities %+v", metadata)
	}
}

func TestMetadataDocumentClientFlow(t *testing.T) {
	env := newTestEnv(t)
	// A loopback redirect on any port matches http://localhost/callback
	redirectURI := "http://localhost:53117/callback"
	request := env.consent(authorizeQuery(env.clientID, redirectURI, nil))

	details := env.do(http.MethodGet, "/oauth/authorize/request?request="+url.QueryEscape(request), "", "")
	var info RequestDetails
	_ = json.Unmarshal(details.Body.Bytes(), &info)
	if details.Code != http.StatusOK || info.ClientName != "Test Assistant" || info.Resource != testResource ||
		!slices.Equal(info.Scopes, []string{"read", "write", ScopeOfflineAccess}) {
		t.Fatalf("details: %d %+v", details.Code, info)
	}

	answer := env.approve(request)
	if answer.Get("state") != testState || answer.Get("iss") != "https://api.example.com" || answer.Get("code") == "" {
		t.Fatalf("authorization response %v", answer)
	}

	status, tokens := env.token(url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {env.clientID},
		"code":          {answer.Get("code")},
		"redirect_uri":  {redirectURI},
		"code_verifier": {testVerifier},
		"resource":      {testResource},
	})
	if status != http.StatusOK || tokens.AccessToken == "" || tokens.RefreshToken == "" {
		t.Fatalf("token: %d %+v", status, tokens)
	}

	var stored authclient.AuthSession
	if err := env.db.Where("client_id = ?", env.clientID).Take(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.UserID != 7 || stored.AccountID != 9 || !slices.Equal([]string(stored.GrantedAudience), []string{testResource}) {
		t.Fatalf("stored session %+v", stored)
	}
	_, introspected, err := env.provider.IntrospectToken(serverprovider.NewContext(context.Background()),
		tokens.AccessToken, fosite.AccessToken, &serverprovider.Session{})
	if err != nil || !slices.Equal([]string(introspected.GetGrantedAudience()), []string{testResource}) ||
		!slices.Contains([]string(introspected.GetGrantedScopes()), "write") {
		t.Fatalf("introspection: %v %v", err, introspected)
	}

	// Refresh rotates: the new token works, the old one is invalid_grant
	refreshed := url.Values{"grant_type": {"refresh_token"}, "client_id": {env.clientID}, "refresh_token": {tokens.RefreshToken}}
	status, next := env.token(refreshed)
	if status != http.StatusOK || next.RefreshToken == "" || next.RefreshToken == tokens.RefreshToken {
		t.Fatalf("refresh: %d %+v", status, next)
	}
	status, reused := env.token(refreshed)
	if status != http.StatusBadRequest || reused.Error != "invalid_grant" {
		t.Fatalf("reused refresh token: %d %+v", status, reused)
	}
}

func TestDynamicRegistrationFlow(t *testing.T) {
	env := newTestEnv(t)
	response := env.do(http.MethodPost, "/oauth/register", `{
		"redirect_uris": ["http://127.0.0.1:33418/callback", "cursor://anysphere.cursor-mcp/oauth/callback"],
		"token_endpoint_auth_method": "none",
		"grant_types": ["authorization_code", "refresh_token"],
		"client_name": "Cursor"
	}`, "application/json")
	var registered RegistrationResponse
	_ = json.Unmarshal(response.Body.Bytes(), &registered)
	if response.Code != http.StatusCreated || registered.ClientID == "" || registered.ClientSecret != "" {
		t.Fatalf("register: %d %s", response.Code, response.Body.String())
	}

	// fosite matches 127.0.0.1 on any port
	redirectURI := "http://127.0.0.1:40001/callback"
	answer := env.approve(env.consent(authorizeQuery(registered.ClientID, redirectURI, nil)))
	status, tokens := env.token(url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {registered.ClientID},
		"code":          {answer.Get("code")},
		"redirect_uri":  {redirectURI},
		"code_verifier": {testVerifier},
	})
	if status != http.StatusOK || tokens.RefreshToken == "" {
		t.Fatalf("token: %d %+v", status, tokens)
	}
}

func TestConfidentialRegistration(t *testing.T) {
	env := newTestEnv(t)
	response := env.do(http.MethodPost, "/oauth/register",
		`{"redirect_uris": ["https://client.example.com/cb"], "grant_types": ["authorization_code"]}`, "application/json")
	var registered RegistrationResponse
	_ = json.Unmarshal(response.Body.Bytes(), &registered)
	if response.Code != http.StatusCreated || registered.ClientSecret == "" ||
		registered.TokenEndpointAuthMethod != authMethodSecretBasic {
		t.Fatalf("register: %d %s", response.Code, response.Body.String())
	}
	var stored authclient.AuthClient
	if err := env.db.Where("id = ?", registered.ClientID).Take(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Public || stored.Secret == registered.ClientSecret || !strings.HasPrefix(stored.Secret, "$2") {
		t.Fatalf("the secret must be stored hashed: %+v", stored)
	}
}

func TestRegistrationRefusesBadMetadata(t *testing.T) {
	env := newTestEnv(t)
	for name, body := range map[string]string{
		"no redirect":     `{"token_endpoint_auth_method": "none"}`,
		"plain http":      `{"redirect_uris": ["http://evil.example.com/cb"]}`,
		"javascript":      `{"redirect_uris": ["javascript:alert(1)"]}`,
		"fragment":        `{"redirect_uris": ["https://client.example.com/cb#x"]}`,
		"implicit":        `{"redirect_uris": ["https://client.example.com/cb"], "response_types": ["token"]}`,
		"password grant":  `{"redirect_uris": ["https://client.example.com/cb"], "grant_types": ["password"]}`,
		"private key jwt": `{"redirect_uris": ["https://client.example.com/cb"], "token_endpoint_auth_method": "private_key_jwt"}`,
		"unknown scope":   `{"redirect_uris": ["https://client.example.com/cb"], "scope": "admin"}`,
		"not json":        `redirect_uris=x`,
	} {
		response := env.do(http.MethodPost, "/oauth/register", body, "application/json")
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, response.Code, response.Body.String())
		}
	}
}

func TestAuthorizeRefusals(t *testing.T) {
	env := newTestEnv(t)
	redirectURI := "https://assistant.example.com/callback"
	cases := map[string]struct {
		extra url.Values
		error string
	}{
		"no PKCE":        {url.Values{"code_challenge": nil, "code_challenge_method": nil}, "invalid_request"},
		"plain PKCE":     {url.Values{"code_challenge_method": {"plain"}}, "invalid_request"},
		"other resource": {url.Values{"resource": {"https://other.example.com/mcp"}}, "invalid_target"},
		"two resources":  {url.Values{"resource": {testResource, testResource + "2"}}, "invalid_target"},
		"unknown scope":  {url.Values{"scope": {"admin"}}, "invalid_scope"},
	}
	for name, testCase := range cases {
		query := authorizeQuery(env.clientID, redirectURI, testCase.extra)
		for key, values := range testCase.extra {
			if values == nil {
				query.Del(key)
			}
		}
		response := env.do(http.MethodGet, "/oauth/authorize?"+query.Encode(), "", "")
		location, _ := url.Parse(response.Header().Get("Location"))
		if location == nil || location.Host != "assistant.example.com" || location.Query().Get("error") != testCase.error ||
			location.Query().Get("iss") != "https://api.example.com" {
			t.Errorf("%s: %d %s", name, response.Code, response.Header().Get("Location"))
		}
	}

	// An unregistered redirect URI is never redirected to
	response := env.do(http.MethodGet, "/oauth/authorize?"+authorizeQuery(env.clientID, "https://evil.example.com/cb", nil).Encode(), "", "")
	if location := response.Header().Get("Location"); strings.Contains(location, "evil.example.com") {
		t.Errorf("redirected to an unregistered URI: %s", location)
	}
}

func TestResourceDefaultsToTheOnlyOne(t *testing.T) {
	env := newTestEnv(t)
	query := authorizeQuery(env.clientID, "https://assistant.example.com/callback", nil)
	query.Del("resource")
	request := env.consent(query)
	details := env.do(http.MethodGet, "/oauth/authorize/request?request="+url.QueryEscape(request), "", "")
	var info RequestDetails
	_ = json.Unmarshal(details.Body.Bytes(), &info)
	if info.Resource != testResource {
		t.Fatalf("resource %q", info.Resource)
	}
}

func TestDecisionRefusals(t *testing.T) {
	env := newTestEnv(t)
	request := env.consent(authorizeQuery(env.clientID, "https://assistant.example.com/callback", nil))

	// Denied: the client gets access_denied
	denied := env.decide(request, false)
	var result DecisionResult
	_ = json.Unmarshal(denied.Body.Bytes(), &result)
	if denied.Code != http.StatusOK || !strings.Contains(result.RedirectTo, "error=access_denied") {
		t.Fatalf("deny: %d %s", denied.Code, denied.Body.String())
	}

	// Tampered request
	if response := env.decide(request[:len(request)-2]+"AA", true); response.Code != http.StatusBadRequest {
		t.Errorf("tampered: %d", response.Code)
	}

	// Expired request
	env.server.now = func() time.Time { return time.Now().Add(time.Hour) }
	if response := env.decide(request, true); response.Code != http.StatusBadRequest {
		t.Errorf("expired: %d", response.Code)
	}
	env.server.now = time.Now

	// Not signed in
	env.userID = 0
	if response := env.decide(request, true); response.Code != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", response.Code)
	}
}

func TestDefaultIdentifyNeedsALoginSession(t *testing.T) {
	server := &Server{options: Options{ApproveAuthorizers: []string{"jwt"}}}
	if _, _, ok := server.identifyFromSession(httptest.NewRequest(http.MethodPost, "/", nil)); ok {
		t.Fatal("a request without a login session was accepted")
	}
}

func TestMetadataDocumentRefusals(t *testing.T) {
	documents := newMetadataDocuments(MetadataDocumentOptions{}, clientScopes{})
	base := clientDocument{ClientID: "https://c.example.com/client.json", RedirectURIs: []string{"https://c.example.com/cb"}}
	if _, err := documents.newClient(base.ClientID, base); err != nil {
		t.Fatalf("valid document refused: %v", err)
	}
	for name, change := range map[string]func(*clientDocument){
		"other client_id": func(document *clientDocument) { document.ClientID = "https://evil.example.com/client.json" },
		"secret":          func(document *clientDocument) { document.ClientSecret = "x" },
		"confidential":    func(document *clientDocument) { document.TokenEndpointAuthMethod = "client_secret_basic" },
		"no redirects":    func(document *clientDocument) { document.RedirectURIs = nil },
		"http redirect":   func(document *clientDocument) { document.RedirectURIs = []string{"http://c.example.com/cb"} },
		"password grant":  func(document *clientDocument) { document.GrantTypes = []string{"password"} },
	} {
		document := base
		change(&document)
		if _, err := documents.newClient(base.ClientID, document); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, id := range []string{"http://c.example.com/client.json", "https://c.example.com/", "https://c.example.com/a/../b"} {
		if _, _, err := documents.fetch(context.Background(), id); err == nil {
			t.Errorf("%s: fetched", id)
		}
	}
}

func TestPublicHTTPClientRefusesInternalAddresses(t *testing.T) {
	internal := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer internal.Close()
	if response, err := PublicHTTPClient(time.Second).Get(internal.URL); err == nil {
		_ = response.Body.Close()
		t.Fatal("a loopback address was reached")
	}
	for _, address := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254",
		"100.64.0.1", "0.0.0.0", "::1", "fe80::1", "fc00::1", "::ffff:127.0.0.1", "64:ff9b::a00:1"} {
		if IsPublicAddress(netip.MustParseAddr(address)) {
			t.Errorf("%s is not public", address)
		}
	}
	for _, address := range []string{"8.8.8.8", "2606:4700:4700::1111"} {
		if !IsPublicAddress(netip.MustParseAddr(address)) {
			t.Errorf("%s is public", address)
		}
	}
}

func TestValidRedirectURI(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://claude.ai/api/mcp/auth_callback":          true,
		"http://localhost:6274/oauth/callback":             true,
		"http://127.0.0.1/callback":                        true,
		"http://[::1]:8080/callback":                       true,
		"vscode://vscode.github-authentication/did":        true,
		"http://example.com/callback":                      false,
		"https://example.com/cb#fragment":                  false,
		"https://user:pass@example.com/cb":                 false,
		"data:text/html,x":                                 false,
		"/relative":                                        false,
		"https://example.com/" + strings.Repeat("a", 3000): false,
	} {
		if got := validRedirectURI(raw); got != want {
			t.Errorf("%.60s: %v", raw, got)
		}
	}
}

func TestNewValidatesOptions(t *testing.T) {
	valid := Options{Issuer: "https://api.example.com", Provider: fosite.NewOAuth2Provider(nil, nil),
		ConsentURL: "https://app.example.com/consent", Secret: make([]byte, 32),
		DisableRegistration: true, DisableClientMetadataDocuments: true}
	if _, err := New(valid); err != nil {
		t.Fatalf("valid options: %v", err)
	}
	for name, change := range map[string]func(*Options){
		"http issuer":  func(options *Options) { options.Issuer = "http://api.example.com" },
		"short secret": func(options *Options) { options.Secret = []byte("short") },
		"no consent":   func(options *Options) { options.ConsentURL = "" },
		"no provider":  func(options *Options) { options.Provider = nil },
		"no storage":   func(options *Options) { options.DisableRegistration = false },
		"bad resource": func(options *Options) { options.Resources = []string{"mcp"} },
	} {
		options := valid
		change(&options)
		if _, err := New(options); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestClientAssertionsAreRefused(t *testing.T) {
	env := newTestEnv(t)
	form := url.Values{
		"grant_type":            {"client_credentials"},
		"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
		"client_assertion":      {"eyJhbGciOiJSUzI1NiJ9.e30.x"},
	}
	for _, path := range []string{"/oauth/token", "/oauth/revoke"} {
		response := env.do(http.MethodPost, path, form.Encode(), "application/x-www-form-urlencoded")
		if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), "invalid_client") {
			t.Errorf("%s: %d %s", path, response.Code, response.Body.String())
		}
	}
}

// fosite reads multipart bodies too, so they must not carry an assertion
// past the check.
func TestMultipartBodiesAreRefused(t *testing.T) {
	env := newTestEnv(t)
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for name, value := range map[string]string{
		"grant_type":            "client_credentials",
		"client_assertion_type": "urn:ietf:params:oauth:client-assertion-type:jwt-bearer",
		"client_assertion":      "eyJhbGciOiJSUzI1NiJ9.e30.x",
	} {
		if err := form.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/oauth/token", "/oauth/revoke"} {
		response := env.do(http.MethodPost, path, body.String(), form.FormDataContentType())
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "invalid_request") {
			t.Errorf("%s: %d %s", path, response.Code, response.Body.String())
		}
	}
}
