// Package mcphttp serves an MCP server over HTTP: the /mcp endpoint behind
// bearer verification, OAuth protected resource metadata (RFC 9728) for
// clients that sign in with OAuth, health probes and graceful shutdown.
//
//	POST /mcp  -> request id -> recover -> cross-origin protection
//	           -> bearer verification (401 + WWW-Authenticate) -> MCP handler
//	GET /.well-known/oauth-protected-resource[/mcp] -> metadata (OAuth only)
//	GET /health, /healthcheck, /readiness
package mcphttp

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"go.uber.org/zap"

	"github.com/geniusrabbit/blaze-api/mcp/mcpauth"
)

const protectedResourcePath = "/.well-known/oauth-protected-resource"

// Options of the HTTP server.
type Options struct {
	// Listen address, e.g. ":8080".
	Listen string
	// Path of the MCP endpoint. Default "/mcp".
	Path string
	// MCP is the MCP handler (mcpkit.Server.Handler). Required.
	MCP http.Handler
	// Verifier checks bearer tokens (mcpauth.TokenVerifier). Required.
	Verifier sdkauth.TokenVerifier

	// Resource is the canonical public URL of the MCP endpoint, exactly as
	// users enter it in clients (https://mcp.example.com/mcp). Required
	// with OAuth.
	Resource string
	// AuthorizationServers enables OAuth sign-in: the issuer URL of the
	// authorization server (the blaze-api service). Claude uses only the
	// first entry. Empty: API keys only, no OAuth metadata is served.
	AuthorizationServers []string
	// ScopesSupported advertised to OAuth clients; they request these
	// scopes. Default: read, write.
	ScopesSupported []string
	// ResourceName and ResourceDocumentation are shown by some clients.
	ResourceName          string
	ResourceDocumentation string

	// Readiness, if set, backs /readiness (e.g. ping the API).
	Readiness func(context.Context) error
	// ToolTimeout of the MCP server; shutdown drains longer. Default 60s.
	ToolTimeout time.Duration
	// ReadHeaderTimeout default 10s, IdleTimeout default 120s.
	ReadHeaderTimeout time.Duration
	IdleTimeout       time.Duration
	// Logger; default no-op.
	Logger *zap.Logger
}

// Server is the HTTP server.
type Server struct {
	options Options
	handler http.Handler
}

// New validates options and builds the routes.
func New(options Options) (*Server, error) {
	if options.MCP == nil || options.Verifier == nil {
		return nil, errors.New("mcphttp: MCP and Verifier are required")
	}
	if options.Path == "" {
		options.Path = "/mcp"
	}
	if options.ToolTimeout <= 0 {
		options.ToolTimeout = 60 * time.Second
	}
	if options.ReadHeaderTimeout <= 0 {
		options.ReadHeaderTimeout = 10 * time.Second
	}
	if options.IdleTimeout <= 0 {
		options.IdleTimeout = 120 * time.Second
	}
	if options.Logger == nil {
		options.Logger = zap.NewNop()
	}
	if options.ScopesSupported == nil {
		options.ScopesSupported = []string{mcpauth.ScopeRead, mcpauth.ScopeWrite}
	}
	if len(options.AuthorizationServers) > 0 {
		if options.Resource == "" {
			return nil, errors.New("mcphttp: Resource is required with AuthorizationServers")
		}
		parsed, err := url.Parse(options.Resource)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" {
			return nil, errors.New("mcphttp: Resource must be an absolute URL")
		}
	}
	server := &Server{options: options}
	server.handler = server.routes()
	return server, nil
}

// Handler returns the routes (for tests or a custom http.Server).
func (server *Server) Handler() http.Handler { return server.handler }

// ProtectedResourceMetadataURL is the URL clients read the OAuth metadata
// from, or "" when OAuth is off.
func (server *Server) ProtectedResourceMetadataURL() string {
	if len(server.options.AuthorizationServers) == 0 {
		return ""
	}
	resource, _ := url.Parse(server.options.Resource)
	return resource.Scheme + "://" + resource.Host + protectedResourcePath + strings.TrimRight(resource.Path, "/")
}

func (server *Server) routes() http.Handler {
	mux := http.NewServeMux()
	bearer := sdkauth.RequireBearerToken(server.options.Verifier, &sdkauth.RequireBearerTokenOptions{
		// With OAuth on, a 401 points clients to the metadata; that starts sign-in.
		ResourceMetadataURL: server.ProtectedResourceMetadataURL(),
	})
	protection := http.NewCrossOriginProtection()
	mux.Handle(server.options.Path, protection.Handler(bearer(server.options.MCP)))

	if len(server.options.AuthorizationServers) > 0 {
		metadata := sdkauth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
			Resource:               server.options.Resource,
			AuthorizationServers:   server.options.AuthorizationServers,
			ScopesSupported:        server.options.ScopesSupported,
			BearerMethodsSupported: []string{"header"},
			ResourceName:           server.options.ResourceName,
			ResourceDocumentation:  server.options.ResourceDocumentation,
		})
		// Clients probe the path-suffixed document first, then the root one.
		resource, _ := url.Parse(server.options.Resource)
		suffixed := protectedResourcePath + strings.TrimRight(resource.Path, "/")
		mux.Handle(protectedResourcePath, metadata)
		if suffixed != protectedResourcePath {
			mux.Handle(suffixed, metadata)
		}
	}

	mux.HandleFunc("/health", liveness)
	mux.HandleFunc("/healthcheck", liveness)
	mux.HandleFunc("/readiness", server.readiness)

	var handler http.Handler = mux
	handler = failureLog(server.options.Logger, handler)
	handler = recoverPanic(server.options.Logger, handler)
	handler = requestID(handler)
	return handler
}

func liveness(writer http.ResponseWriter, _ *http.Request) {
	writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = writer.Write([]byte("ok"))
}

func (server *Server) readiness(writer http.ResponseWriter, request *http.Request) {
	if server.options.Readiness != nil {
		ctx, cancel := context.WithTimeout(request.Context(), 5*time.Second)
		defer cancel()
		if err := server.options.Readiness(ctx); err != nil {
			server.options.Logger.Warn("not ready", zap.Error(err))
			http.Error(writer, "not ready", http.StatusServiceUnavailable)
			return
		}
	}
	liveness(writer, request)
}

// Run serves until ctx is cancelled, then drains in-flight tool calls for
// longer than the tool timeout (a disconnected client does not cancel one).
func (server *Server) Run(ctx context.Context) error {
	listener, err := net.Listen("tcp", server.options.Listen)
	if err != nil {
		return err
	}
	return server.Serve(ctx, listener)
}

// Serve is Run on an existing listener.
func (server *Server) Serve(ctx context.Context, listener net.Listener) error {
	httpServer := &http.Server{
		Handler:           server.handler,
		ReadHeaderTimeout: server.options.ReadHeaderTimeout,
		IdleTimeout:       server.options.IdleTimeout,
		// A response may take the whole tool timeout.
		WriteTimeout: server.options.ToolTimeout + 30*time.Second,
		BaseContext:  func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
	}
	stopped := make(chan error, 1)
	go func() {
		<-ctx.Done()
		drain, cancel := context.WithTimeout(context.Background(), server.options.ToolTimeout+15*time.Second)
		defer cancel()
		stopped <- httpServer.Shutdown(drain)
	}()
	server.options.Logger.Info("MCP server listening", zap.String("address", listener.Addr().String()),
		zap.String("path", server.options.Path), zap.Bool("oauth", len(server.options.AuthorizationServers) > 0))
	if err := httpServer.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-stopped
}
