// Package mcptest runs an MCP server of this module end to end in tests:
// the real HTTP chain (bearer verification against a fake blaze-api,
// middleware, Streamable HTTP) and a go-sdk client that connects with a
// bearer token.
//
//	h := mcptest.New(t, func(client *upstream.Client) *mcpkit.Server { return buildServer(client) })
//	h.Upstream.AddCredential("key-1", mcptest.Credential{UserID: 1, AccountID: 2, Scopes: []string{"READ"}})
//	h.Upstream.Handle("ListThings", func(call mcptest.UpstreamCall) mcptest.UpstreamAnswer { ... })
//	session := h.Connect(t, "key-1")
package mcptest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/geniusrabbit/blaze-api/mcp/mcpauth"
	"github.com/geniusrabbit/blaze-api/mcp/mcphttp"
	"github.com/geniusrabbit/blaze-api/mcp/mcpkit"
	"github.com/geniusrabbit/blaze-api/mcp/upstream"
)

// Credential is what the fake API answers to currentCredential for a token.
type Credential struct {
	UserID     uint64
	AccountID  uint64
	Authorizer string
	// Scopes as the API writes them: READ, WRITE. Nil: not limited.
	Scopes    []string
	ExpiresAt *time.Time
	Audience  []string
}

// UpstreamCall is one GraphQL request the fake API received.
type UpstreamCall struct {
	Operation string
	Token     string
	Variables json.RawMessage
	Header    http.Header
}

// UpstreamAnswer is what the fake API sends back. Errors are GraphQL error
// objects ({"message": ..., "extensions": {"code": ...}}).
type UpstreamAnswer struct {
	Status int
	Data   any
	Errors []map[string]any
}

// ErrorAnswer is a GraphQL error answer with extensions.code.
func ErrorAnswer(code, message string) UpstreamAnswer {
	return UpstreamAnswer{Errors: []map[string]any{{"message": message, "extensions": map[string]any{"code": code}}}}
}

// Upstream is a fake blaze-api GraphQL endpoint.
type Upstream struct {
	*httptest.Server

	mutex       sync.Mutex
	credentials map[string]Credential
	handlers    map[string]func(UpstreamCall) UpstreamAnswer
	calls       []UpstreamCall
}

// NewUpstream starts a fake API; it answers MCPVerifyCredential from the
// credentials added with AddCredential.
func NewUpstream(t testing.TB) *Upstream {
	t.Helper()
	fake := &Upstream{credentials: map[string]Credential{}, handlers: map[string]func(UpstreamCall) UpstreamAnswer{}}
	fake.Server = httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(fake.Close)
	fake.Handle("MCPVerifyCredential", fake.verifyCredential)
	return fake
}

// Endpoint is the GraphQL URL of the fake API.
func (fake *Upstream) Endpoint() string { return fake.URL + "/graphql" }

// AddCredential makes token valid.
func (fake *Upstream) AddCredential(token string, credential Credential) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	if credential.Authorizer == "" {
		credential.Authorizer = mcpauth.AuthorizerAPIKey
	}
	fake.credentials[token] = credential
}

// RevokeCredential makes token invalid.
func (fake *Upstream) RevokeCredential(token string) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	delete(fake.credentials, token)
}

// Handle answers the operation with handler.
func (fake *Upstream) Handle(operation string, handler func(UpstreamCall) UpstreamAnswer) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	fake.handlers[operation] = handler
}

// Calls returns the requests received so far.
func (fake *Upstream) Calls() []UpstreamCall {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	return append([]UpstreamCall(nil), fake.calls...)
}

// Valid reports whether token is a known credential (for custom handlers).
func (fake *Upstream) Valid(token string) bool {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	_, ok := fake.credentials[token]
	return ok
}

func (fake *Upstream) serve(writer http.ResponseWriter, request *http.Request) {
	var body struct {
		OperationName string          `json:"operationName"`
		Variables     json.RawMessage `json:"variables"`
	}
	_ = json.NewDecoder(request.Body).Decode(&body)
	token := ""
	if value := request.Header.Get("Authorization"); len(value) > len("Bearer ") {
		token = value[len("Bearer "):]
	}
	call := UpstreamCall{Operation: body.OperationName, Token: token, Variables: body.Variables, Header: request.Header.Clone()}
	fake.mutex.Lock()
	fake.calls = append(fake.calls, call)
	handler := fake.handlers[body.OperationName]
	fake.mutex.Unlock()

	answer := ErrorAnswer("GRAPHQL_VALIDATION_FAILED", "unknown operation")
	answer.Status = http.StatusUnprocessableEntity
	if handler != nil {
		answer = handler(call)
	}
	payload := map[string]any{"data": answer.Data}
	if len(answer.Errors) > 0 {
		payload["errors"] = answer.Errors
	}
	writer.Header().Set("Content-Type", "application/json")
	if answer.Status != 0 {
		writer.WriteHeader(answer.Status)
	}
	_ = json.NewEncoder(writer).Encode(payload)
}

func (fake *Upstream) verifyCredential(call UpstreamCall) UpstreamAnswer {
	fake.mutex.Lock()
	credential, ok := fake.credentials[call.Token]
	fake.mutex.Unlock()
	if !ok {
		return ErrorAnswer("UNAUTHENTICATED", "authorization required")
	}
	return UpstreamAnswer{Data: map[string]any{"currentCredential": map[string]any{
		"userID":     credential.UserID,
		"accountID":  credential.AccountID,
		"authorizer": credential.Authorizer,
		"scopes":     credential.Scopes,
		"expiresAt":  credential.ExpiresAt,
		"audience":   credential.Audience,
	}}}
}

// Options adjust the harness.
type Options struct {
	// Resource and AuthorizationServers turn OAuth metadata on.
	Resource             string
	AuthorizationServers []string
	// Cache of the verifier; nil means no cache, so revocation is immediate.
	Cache *mcpauth.Cache
}

// Harness is a running MCP server with a fake API.
type Harness struct {
	Upstream *Upstream
	Client   *upstream.Client
	MCP      *mcpkit.Server
	HTTP     *httptest.Server
	// URL of the MCP endpoint.
	URL string
}

// New starts the MCP server built by build against a fake API.
func New(t testing.TB, build func(client *upstream.Client) *mcpkit.Server, options ...Options) *Harness {
	t.Helper()
	var config Options
	if len(options) > 0 {
		config = options[0]
	}
	fake := NewUpstream(t)
	client, err := upstream.New(upstream.Options{
		Endpoint:          fake.Endpoint(),
		UserAgent:         "mcptest",
		OnUnauthenticated: config.Cache.Evict,
	})
	if err != nil {
		t.Fatalf("upstream client: %v", err)
	}
	verifier, err := mcpauth.NewBlazeVerifier(mcpauth.BlazeVerifierOptions{
		Client:   client,
		Cache:    config.Cache,
		Resource: config.Resource,
	})
	if err != nil {
		t.Fatalf("verifier: %v", err)
	}
	server := build(client)
	httpServer, err := mcphttp.New(mcphttp.Options{
		MCP:                  server.Handler(),
		Verifier:             mcpauth.TokenVerifier(verifier),
		Resource:             config.Resource,
		AuthorizationServers: config.AuthorizationServers,
	})
	if err != nil {
		t.Fatalf("mcphttp: %v", err)
	}
	running := httptest.NewServer(httpServer.Handler())
	t.Cleanup(running.Close)
	return &Harness{Upstream: fake, Client: client, MCP: server, HTTP: running, URL: running.URL + "/mcp"}
}

// Connect opens an MCP client session that sends token as the bearer.
func (harness *Harness) Connect(t testing.TB, token string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "mcptest", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   harness.URL,
		HTTPClient: &http.Client{Transport: bearerTransport{token: token}},
		MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

type bearerTransport struct{ token string }

func (transport bearerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("Authorization", "Bearer "+transport.token)
	return http.DefaultTransport.RoundTrip(request)
}
