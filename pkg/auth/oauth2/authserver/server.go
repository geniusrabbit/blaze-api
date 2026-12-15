// Package authserver serves the HTTP endpoints of an OAuth 2.1
// authorization server on top of the fosite provider of a blaze-api
// service, as MCP clients (Claude, ChatGPT, Cursor, VS Code, Codex, Gemini
// CLI, ...) expect them:
//
//   - authorization server metadata (RFC 8414)
//   - the authorization endpoint with PKCE S256 and resource indicators
//     (RFC 8707), and a consent step done by the service's front-end
//   - the token endpoint (authorization code, refresh token with rotation)
//     and token revocation (RFC 7009)
//   - dynamic client registration (RFC 7591)
//   - clients identified by a metadata document URL (OAuth Client ID
//     Metadata Documents)
//
// Tokens are bound to the user and account that approved the request, so a
// client such as Claude is shared by every user who connects it.
package authserver

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/ory/fosite"
	"go.uber.org/zap"

	"github.com/geniusrabbit/blaze-api/pkg/auth/oauth2/serverprovider"
	"github.com/geniusrabbit/blaze-api/repository/authclient"
)

// Scopes that grants of this server may carry besides the API scopes.
const (
	ScopeOfflineAccess = "offline_access"
	ScopeOffline       = "offline"
)

// Default values of Options.
const (
	DefaultPathPrefix               = "/oauth"
	DefaultRequestLifetime          = 10 * time.Minute
	DefaultRegisteredClientLifetime = 5 * 365 * 24 * time.Hour
)

// ClientStorage is what the server needs from the OAuth storage:
// serverprovider.DatabaseStorage implements it.
type ClientStorage interface {
	SetClientResolver(resolver serverprovider.ClientResolver)
	CreateClient(ctx context.Context, client *authclient.AuthClient) error
}

// Identify returns the signed-in user and account of a consent decision.
// The default reads the session that the service's auth middleware put in
// the request context and accepts only login sessions (Options.ApproveAuthorizers).
type Identify func(request *http.Request) (userID, accountID uint64, ok bool)

// Options of the authorization server.
type Options struct {
	// Issuer is the public base URL of the API, e.g. https://api.example.com.
	// MCP servers list it in their authorization_servers.
	Issuer string
	// Provider is the service's fosite provider (serverprovider.NewProvider).
	Provider fosite.OAuth2Provider
	// Storage is the provider's storage. Required for dynamic registration
	// and client metadata documents.
	Storage ClientStorage
	// ConsentURL is the front-end page that shows the request to the
	// signed-in user, e.g. https://app.example.com/oauth/consent. It gets the
	// query parameter "request"; see the package README for its protocol.
	ConsentURL string
	// Secret signs pending authorization requests; at least 32 bytes.
	Secret []byte
	// Resources are the resource indicators (RFC 8707) tokens may be issued
	// for: the public URLs of the service's MCP servers. When there is one,
	// requests without a resource get it.
	Resources []string
	// ScopesSupported are the API scopes clients may ask for. Default read
	// and write.
	ScopesSupported []string
	// ApproveAuthorizers are the authorizer codes of sessions that may
	// approve a request. Default: "jwt" (a signed-in user of the front-end).
	ApproveAuthorizers []string
	// Identify overrides how the approving user is found.
	Identify Identify
	// DisableRegistration turns dynamic client registration off.
	DisableRegistration bool
	// DisableClientMetadataDocuments turns client ids that are URLs off.
	DisableClientMetadataDocuments bool
	// MetadataDocuments configures how client metadata documents are fetched.
	MetadataDocuments MetadataDocumentOptions
	// PathPrefix of the endpoints. Default "/oauth".
	PathPrefix string
	// RequestLifetime is how long the user has to approve. Default 10 minutes.
	RequestLifetime time.Duration
	// RegisteredClientLifetime is how long a dynamically registered client
	// stays valid. Default five years.
	RegisteredClientLifetime time.Duration
	// ServiceDocumentation is an optional URL listed in the metadata.
	ServiceDocumentation string
	Logger               *zap.Logger
}

// Server serves the authorization server endpoints.
type Server struct {
	options   Options
	issuer    *url.URL
	documents *metadataDocuments
	clients   clientScopes
	now       func() time.Time
}

// New validates the options and returns the server. It installs the client
// metadata document resolver in the storage.
func New(options Options) (*Server, error) {
	issuer, err := url.Parse(strings.TrimRight(options.Issuer, "/"))
	switch {
	case err != nil || issuer.Host == "" || issuer.RawQuery != "" || issuer.Fragment != "":
		return nil, errors.New("authserver: Issuer must be an absolute URL without query or fragment")
	case issuer.Scheme != "https" && !isLoopbackHost(issuer.Hostname()):
		return nil, errors.New("authserver: Issuer must use https")
	case options.Provider == nil:
		return nil, errors.New("authserver: Provider is required")
	case len(options.Secret) < 32:
		return nil, errors.New("authserver: Secret must have at least 32 bytes")
	case options.ConsentURL == "":
		return nil, errors.New("authserver: ConsentURL is required")
	case options.Storage == nil && (!options.DisableRegistration || !options.DisableClientMetadataDocuments):
		return nil, errors.New("authserver: Storage is required for client registration and metadata documents")
	}
	for _, resource := range options.Resources {
		if parsed, err := url.Parse(resource); err != nil || parsed.Host == "" || parsed.Fragment != "" {
			return nil, errors.New("authserver: Resources must be absolute URLs without fragment")
		}
	}
	if options.ScopesSupported == nil {
		options.ScopesSupported = []string{"read", "write"}
	}
	if options.ApproveAuthorizers == nil {
		options.ApproveAuthorizers = []string{"jwt"}
	}
	if options.PathPrefix == "" {
		options.PathPrefix = DefaultPathPrefix
	}
	options.PathPrefix = "/" + strings.Trim(options.PathPrefix, "/")
	if options.RequestLifetime <= 0 {
		options.RequestLifetime = DefaultRequestLifetime
	}
	if options.RegisteredClientLifetime <= 0 {
		options.RegisteredClientLifetime = DefaultRegisteredClientLifetime
	}
	if options.Logger == nil {
		options.Logger = zap.NewNop()
	}
	server := &Server{
		options: options,
		issuer:  issuer,
		clients: clientScopes{
			scopes:   append(append([]string{}, options.ScopesSupported...), ScopeOfflineAccess, ScopeOffline),
			audience: append([]string{}, options.Resources...),
		},
		now: time.Now,
	}
	if server.options.Identify == nil {
		server.options.Identify = server.identifyFromSession
	}
	if !options.DisableClientMetadataDocuments {
		server.documents = newMetadataDocuments(options.MetadataDocuments, server.clients)
		options.Storage.SetClientResolver(server.documents)
	}
	return server, nil
}

// clientScopes are the scopes and audience of clients this server creates
// (registered and metadata document clients).
type clientScopes struct {
	scopes   []string
	audience []string
}

// Endpoint paths, relative to the issuer's host.
func (server *Server) path(name string) string {
	return strings.TrimRight(server.issuer.Path, "/") + server.options.PathPrefix + name
}

func (server *Server) endpoint(name string) string {
	return server.issuer.Scheme + "://" + server.issuer.Host + server.path(name)
}

// MetadataPath is the path of the authorization server metadata.
func (server *Server) MetadataPath() string {
	return "/.well-known/oauth-authorization-server" + strings.TrimRight(server.issuer.Path, "/")
}

// Handler serves every endpoint. Mount it on the service's router at the
// root, behind the auth middleware (the consent decision needs the
// signed-in user). Paths it does not serve answer 404.
func (server *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET "+server.MetadataPath(), cors(http.HandlerFunc(server.metadata)))
	if server.MetadataPath() != "/.well-known/oauth-authorization-server" {
		// Some clients ignore the issuer path (RFC 8414 section 3.1)
		mux.Handle("GET /.well-known/oauth-authorization-server", cors(http.HandlerFunc(server.metadata)))
	}
	mux.HandleFunc("GET "+server.path("/authorize"), server.authorize)
	mux.Handle("GET "+server.path("/authorize/request"), cors(http.HandlerFunc(server.requestDetails)))
	mux.HandleFunc("POST "+server.path("/authorize/decision"), server.decision)
	mux.Handle("POST "+server.path("/token"), cors(http.HandlerFunc(server.token)))
	mux.Handle("POST "+server.path("/revoke"), cors(http.HandlerFunc(server.revoke)))
	if !server.options.DisableRegistration {
		mux.Handle("POST "+server.path("/register"), cors(http.HandlerFunc(server.register)))
	}
	preflight := cors(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	for _, name := range []string{"/token", "/revoke", "/register", "/authorize/request"} {
		mux.Handle("OPTIONS "+server.path(name), preflight)
	}
	mux.Handle("OPTIONS "+server.MetadataPath(), preflight)
	return mux
}

// Paths lists the paths Handler serves, for routers that mount handlers
// path by path (e.g. chi's Handle).
func (server *Server) Paths() []string {
	paths := []string{
		server.MetadataPath(),
		server.path("/authorize"),
		server.path("/authorize/request"),
		server.path("/authorize/decision"),
		server.path("/token"),
		server.path("/revoke"),
	}
	if server.MetadataPath() != "/.well-known/oauth-authorization-server" {
		paths = append(paths, "/.well-known/oauth-authorization-server")
	}
	if !server.options.DisableRegistration {
		paths = append(paths, server.path("/register"))
	}
	return paths
}

// cors lets browser-based clients (e.g. the MCP Inspector) read the public
// endpoints. They use no cookies, so any origin is safe.
func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Origin") != "" && writer.Header().Get("Access-Control-Allow-Origin") == "" {
			header := writer.Header()
			header.Set("Access-Control-Allow-Origin", "*")
			header.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			header.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, MCP-Protocol-Version")
			header.Set("Access-Control-Max-Age", "3600")
		}
		next.ServeHTTP(writer, request)
	})
}

func isLoopbackHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}
