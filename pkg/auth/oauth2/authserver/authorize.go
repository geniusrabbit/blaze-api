package authserver

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ory/fosite"
	"go.uber.org/zap"

	"github.com/geniusrabbit/blaze-api/pkg/auth/oauth2/serverprovider"
	"github.com/geniusrabbit/blaze-api/pkg/context/session"
)

const (
	grantAuthorizationCode = "authorization_code"
	grantRefreshToken      = "refresh_token"

	maxPendingRequestBytes = 8 << 10
)

var (
	errInvalidTarget = &fosite.RFC6749Error{
		ErrorField:       "invalid_target",
		DescriptionField: "The requested resource is invalid, unknown, or malformed.",
		CodeField:        http.StatusBadRequest,
	}
	errPKCERequired = fosite.ErrInvalidRequest.WithHint("PKCE with code_challenge_method S256 is required.")
	errCodeOnly     = fosite.ErrUnsupportedResponseType.WithHint("Only response_type code is supported.")
	errBadRequest   = errors.New("invalid or expired authorization request")
)

// pendingRequest is an authorization request waiting for the user's
// decision. It travels through the front-end signed, so the server keeps
// no state between the steps.
type pendingRequest struct {
	Query     string `json:"q"`
	ExpiresAt int64  `json:"e"`
}

func (server *Server) signRequest(query url.Values) string {
	payload, _ := json.Marshal(pendingRequest{
		Query:     query.Encode(),
		ExpiresAt: server.now().Add(server.options.RequestLifetime).Unix(),
	})
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	return encoded + "." + base64.RawURLEncoding.EncodeToString(server.mac(encoded))
}

func (server *Server) mac(encoded string) []byte {
	hash := hmac.New(sha256.New, server.options.Secret)
	hash.Write([]byte("blaze-api/authserver/request\x00"))
	hash.Write([]byte(encoded))
	return hash.Sum(nil)
}

func (server *Server) openRequest(token string) (url.Values, time.Time, error) {
	if len(token) > maxPendingRequestBytes {
		return nil, time.Time{}, errBadRequest
	}
	encoded, signature, found := strings.Cut(token, ".")
	if !found {
		return nil, time.Time{}, errBadRequest
	}
	got, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil || !hmac.Equal(got, server.mac(encoded)) {
		return nil, time.Time{}, errBadRequest
	}
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, time.Time{}, errBadRequest
	}
	var pending pendingRequest
	if err := json.Unmarshal(payload, &pending); err != nil {
		return nil, time.Time{}, errBadRequest
	}
	expiresAt := time.Unix(pending.ExpiresAt, 0)
	if !server.now().Before(expiresAt) {
		return nil, time.Time{}, errBadRequest
	}
	query, err := url.ParseQuery(pending.Query)
	if err != nil {
		return nil, time.Time{}, errBadRequest
	}
	return query, expiresAt, nil
}

// parse runs the authorization request through fosite (client, redirect
// URI, scopes, PKCE) and the checks MCP needs (code flow, S256, resource).
func (server *Server) parse(ctx context.Context, query url.Values) (fosite.AuthorizeRequester, string, error) {
	ctx = withRequestedRedirect(ctx, query.Get("redirect_uri"))
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, server.path("/authorize")+"?"+query.Encode(), nil)
	authorizeRequest, err := server.options.Provider.NewAuthorizeRequest(ctx, request)
	if err != nil {
		return authorizeRequest, "", err
	}
	if !authorizeRequest.GetResponseTypes().ExactOne("code") {
		return authorizeRequest, "", errCodeOnly
	}
	form := authorizeRequest.GetRequestForm()
	if form.Get("code_challenge") == "" || form.Get("code_challenge_method") != "S256" {
		return authorizeRequest, "", errPKCERequired
	}
	resource, err := server.resource(form["resource"])
	return authorizeRequest, resource, err
}

// resource picks the resource indicator of a request (RFC 8707).
func (server *Server) resource(requested []string) (string, error) {
	switch {
	case len(requested) > 1:
		return "", errInvalidTarget.WithHint("Request one resource.")
	case len(requested) == 1:
		for _, resource := range server.options.Resources {
			if canonicalResource(resource) == canonicalResource(requested[0]) {
				return resource, nil
			}
		}
		return "", errInvalidTarget
	case len(server.options.Resources) == 1:
		return server.options.Resources[0], nil
	case len(server.options.Resources) == 0:
		return "", nil
	default:
		return "", errInvalidTarget.WithHint("The resource parameter is required.")
	}
}

func canonicalResource(resource string) string {
	parsed, err := url.Parse(resource)
	if err != nil {
		return resource
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	parsed.Host = strings.ToLower(parsed.Host)
	parsed.Fragment = ""
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	return parsed.String()
}

// authorize validates the request and sends the browser to the consent
// page with the signed request.
func (server *Server) authorize(writer http.ResponseWriter, request *http.Request) {
	ctx := serverprovider.NewContext(request.Context())
	authorizeRequest, _, err := server.parse(ctx, request.URL.Query())
	if err != nil {
		server.options.Logger.Debug("authorization request refused", zap.Error(err))
		server.writeAuthorizeError(ctx, writer, authorizeRequest, err)
		return
	}
	consent, _ := url.Parse(server.options.ConsentURL)
	query := consent.Query()
	query.Set("request", server.signRequest(request.URL.Query()))
	consent.RawQuery = query.Encode()
	writer.Header().Set("Cache-Control", "no-store")
	http.Redirect(writer, request, consent.String(), http.StatusFound)
}

// writeAuthorizeError redirects the error to the client when its redirect
// URI is known and valid, and shows it otherwise (fosite decides).
func (server *Server) writeAuthorizeError(ctx context.Context, writer http.ResponseWriter, authorizeRequest fosite.AuthorizeRequester, err error) {
	if authorizeRequest == nil {
		authorizeRequest = fosite.NewAuthorizeRequest()
	}
	recorder := httptest.NewRecorder()
	server.options.Provider.WriteAuthorizeError(ctx, recorder, authorizeRequest, err)
	server.copyWithIssuer(writer, recorder)
}

// copyWithIssuer copies a recorded fosite answer and adds the iss
// parameter (RFC 9207) to a redirect.
func (server *Server) copyWithIssuer(writer http.ResponseWriter, recorder *httptest.ResponseRecorder) {
	for key, values := range recorder.Header() {
		writer.Header()[key] = values
	}
	if location := recorder.Header().Get("Location"); location != "" {
		writer.Header().Set("Location", server.withIssuer(location))
	}
	writer.WriteHeader(recorder.Code)
	_, _ = writer.Write(recorder.Body.Bytes())
}

func (server *Server) withIssuer(location string) string {
	parsed, err := url.Parse(location)
	if err != nil {
		return location
	}
	query := parsed.Query()
	query.Set("iss", server.issuer.String())
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// RequestDetails is what the consent page shows.
type RequestDetails struct {
	ClientID    string    `json:"client_id"`
	ClientName  string    `json:"client_name,omitempty"`
	ClientURI   string    `json:"client_uri,omitempty"`
	LogoURI     string    `json:"logo_uri,omitempty"`
	RedirectURI string    `json:"redirect_uri"`
	Scopes      []string  `json:"scopes"`
	Resource    string    `json:"resource,omitempty"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func (server *Server) requestDetails(writer http.ResponseWriter, request *http.Request) {
	ctx := serverprovider.NewContext(request.Context())
	query, expiresAt, err := server.openRequest(request.URL.Query().Get("request"))
	if err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	authorizeRequest, resource, err := server.parse(ctx, query)
	if err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", errBadRequest.Error())
		return
	}
	details := RequestDetails{
		ClientID:    authorizeRequest.GetClient().GetID(),
		RedirectURI: authorizeRequest.GetRedirectURI().String(),
		Scopes:      server.grantedScopes(authorizeRequest),
		Resource:    resource,
		ExpiresAt:   expiresAt,
	}
	details.ClientName, details.ClientURI, details.LogoURI = server.clientInfo(ctx, authorizeRequest.GetClient())
	writer.Header().Set("Cache-Control", "no-store")
	writeJSON(writer, http.StatusOK, details)
}

func (server *Server) clientInfo(ctx context.Context, client fosite.Client) (name, uri, logo string) {
	if described, ok := client.(*documentClient); ok {
		return described.name, described.uri, described.logo
	}
	if stored := serverprovider.GetContextTargetClient(ctx); stored != nil {
		return stored.Title, "", ""
	}
	return "", "", ""
}

// grantedScopes are the scopes the user is asked to grant: the requested
// ones, plus every API scope the client may have when it asked for none,
// plus offline_access for clients that may refresh, so they get a refresh
// token. Scopes the client may not have are never added.
func (server *Server) grantedScopes(authorizeRequest fosite.AuthorizeRequester) []string {
	client := authorizeRequest.GetClient()
	allowed := func(scope string) bool {
		return fosite.HierarchicScopeStrategy(client.GetScopes(), scope)
	}
	var scopes []string
	for _, scope := range authorizeRequest.GetRequestedScopes() {
		if scope != "" && !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	if !containsAny(scopes, server.options.ScopesSupported) {
		for _, scope := range server.options.ScopesSupported {
			if allowed(scope) {
				scopes = append(scopes, scope)
			}
		}
	}
	if slices.Contains(client.GetGrantTypes(), grantRefreshToken) &&
		!containsAny(scopes, []string{ScopeOfflineAccess, ScopeOffline}) && allowed(ScopeOfflineAccess) {
		scopes = append(scopes, ScopeOfflineAccess)
	}
	return scopes
}

func containsAny(scopes, wanted []string) bool {
	for _, scope := range wanted {
		if slices.Contains(scopes, scope) {
			return true
		}
	}
	return false
}

// Decision is the body of POST {prefix}/authorize/decision.
type Decision struct {
	Request string `json:"request"`
	Approve bool   `json:"approve"`
}

// DecisionResult tells the front-end where to send the browser.
type DecisionResult struct {
	RedirectTo string `json:"redirect_to"`
}

func (server *Server) decision(writer http.ResponseWriter, request *http.Request) {
	userID, accountID, ok := server.options.Identify(request)
	if !ok || userID == 0 || accountID == 0 {
		writeError(writer, http.StatusUnauthorized, "login_required", "Sign in to approve the request.")
		return
	}
	var body Decision
	if err := json.NewDecoder(http.MaxBytesReader(writer, request.Body, maxPendingRequestBytes+1024)).Decode(&body); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", "The body must be JSON.")
		return
	}
	query, _, err := server.openRequest(body.Request)
	if err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	ctx := serverprovider.NewContext(request.Context())
	authorizeRequest, resource, err := server.parse(ctx, query)
	if err == nil && !body.Approve {
		err = fosite.ErrAccessDenied.WithHint("The user denied the request.")
	}
	recorder := httptest.NewRecorder()
	if err != nil {
		server.options.Provider.WriteAuthorizeError(ctx, recorder, authorizeRequestOrEmpty(authorizeRequest), err)
	} else {
		for _, scope := range server.grantedScopes(authorizeRequest) {
			authorizeRequest.GrantScope(scope)
		}
		if resource != "" {
			authorizeRequest.GrantAudience(resource)
		}
		subject := strconv.FormatUint(userID, 10)
		grantSession := serverprovider.NewSession(ctx, subject, subject, "", time.Time{}, "", time.Time{})
		grantSession.UserID, grantSession.AccountID = userID, accountID
		response, responseErr := server.options.Provider.NewAuthorizeResponse(ctx, authorizeRequest, grantSession)
		if responseErr != nil {
			server.options.Logger.Error("authorization response", zap.Error(responseErr))
			server.options.Provider.WriteAuthorizeError(ctx, recorder, authorizeRequest, responseErr)
		} else {
			server.options.Provider.WriteAuthorizeResponse(ctx, recorder, authorizeRequest, response)
		}
	}
	location := recorder.Header().Get("Location")
	if location == "" {
		// The redirect URI itself is invalid: there is nowhere to send the user
		writeError(writer, http.StatusBadRequest, "invalid_request", errBadRequest.Error())
		return
	}
	writer.Header().Set("Cache-Control", "no-store")
	writeJSON(writer, http.StatusOK, DecisionResult{RedirectTo: server.withIssuer(location)})
}

func authorizeRequestOrEmpty(authorizeRequest fosite.AuthorizeRequester) fosite.AuthorizeRequester {
	if authorizeRequest == nil {
		return fosite.NewAuthorizeRequest()
	}
	return authorizeRequest
}

// identifyFromSession reads the user and account that the service's auth
// middleware put in the context.
func (server *Server) identifyFromSession(request *http.Request) (uint64, uint64, bool) {
	ctx := request.Context()
	if !slices.Contains(server.options.ApproveAuthorizers, session.AuthorizerCode(ctx)) {
		return 0, 0, false
	}
	return session.UserID(ctx), session.AccountID(ctx), true
}
