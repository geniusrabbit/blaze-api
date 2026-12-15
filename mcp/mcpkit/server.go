// Package mcpkit builds the MCP server of a blaze-api service: tool
// registration with read/write access, and one receiving middleware that
// every tool call passes through.
//
// The middleware, in order: recovers from a panic; refuses a tool call
// without a verified principal; refuses a tool the credential's scopes do
// not allow; removes the Authorization header from what the handler sees;
// puts the principal's credential into the context for upstream calls;
// applies the tool deadline; replaces any error that is not a ToolError by
// a fixed text; logs one line and updates the metrics.
package mcpkit

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"

	"github.com/geniusrabbit/blaze-api/mcp/mcpauth"
)

// Access says what a tool does: Read tools need the read scope, Write tools
// the write scope and are not registered in a read-only server.
type Access int

const (
	Read Access = iota
	Write
)

// Scope returns the credential scope the access needs.
func (access Access) Scope() string {
	if access == Write {
		return mcpauth.ScopeWrite
	}
	return mcpauth.ScopeRead
}

func (access Access) String() string { return access.Scope() }

// Defaults of Options.
const (
	DefaultToolTimeout     = 60 * time.Second
	DefaultMaxRequestBytes = 1 << 20
)

// Options of the server.
type Options struct {
	// Name and Version identify the server to clients (initialize).
	Name    string
	Version string
	// Title is the human-readable name.
	Title string
	// Instructions tell the model how to use the tools (initialize).
	Instructions string
	// WebsiteURL of the product, shown by some clients.
	WebsiteURL string
	// ReadOnly drops every Write tool: a deployment-wide kill switch for
	// changes. It does not limit the API itself.
	ReadOnly bool
	// ToolTimeout bounds one tool call. Default 60s.
	ToolTimeout time.Duration
	// MaxRequestBytes bounds an MCP request body. Default 1 MiB.
	MaxRequestBytes int64
	// Logger; default no-op. Tool arguments and results are never logged.
	Logger *zap.Logger
	// Registerer receives the tool metrics; nil disables them.
	Registerer prometheus.Registerer
}

// Server is an MCP server whose tools act on a blaze-api service on behalf
// of the verified caller.
type Server struct {
	sdk     *mcp.Server
	options Options
	metrics *metrics

	mutex  sync.RWMutex
	access map[string]Access
}

// NewServer returns an empty server; add tools with AddTool.
func NewServer(options Options) *Server {
	if options.ToolTimeout <= 0 {
		options.ToolTimeout = DefaultToolTimeout
	}
	if options.MaxRequestBytes <= 0 {
		options.MaxRequestBytes = DefaultMaxRequestBytes
	}
	if options.Logger == nil {
		options.Logger = zap.NewNop()
	}
	server := &Server{
		options: options,
		access:  map[string]Access{},
		metrics: newMetrics(options.Registerer),
	}
	server.sdk = mcp.NewServer(&mcp.Implementation{
		Name:       options.Name,
		Title:      options.Title,
		Version:    options.Version,
		WebsiteURL: options.WebsiteURL,
	}, &mcp.ServerOptions{Instructions: options.Instructions})
	server.sdk.AddReceivingMiddleware(server.middleware)
	return server
}

// SDK returns the underlying go-sdk server, e.g. to add prompts or resources.
func (server *Server) SDK() *mcp.Server { return server.sdk }

// Handler returns the Streamable HTTP handler of the server. It is
// stateless (any replica answers any request, no sticky sessions) and
// answers with plain JSON, which passes any proxy. Mount it behind the
// bearer middleware: mcphttp does that.
func (server *Server) Handler() http.Handler {
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server.sdk }, &mcp.StreamableHTTPOptions{
		Stateless:           true,
		JSONResponse:        true,
		MaxRequestBodyBytes: server.options.MaxRequestBytes,
	})
}

// ToolTimeout is the deadline of one tool call (mcphttp drains longer on shutdown).
func (server *Server) ToolTimeout() time.Duration { return server.options.ToolTimeout }

// Call is what a tool handler gets besides its input.
type Call struct {
	// Principal is the verified caller.
	Principal mcpauth.Principal
	// Request is the raw go-sdk request (its Authorization header is removed).
	Request *mcp.CallToolRequest
}

// Handler is a typed tool handler. Return a *ToolError for a specific
// answer; any other error becomes a fixed text (upstream errors keep their
// kind: not_found, permission_denied, ...).
type Handler[In, Out any] func(ctx context.Context, call Call, input In) (Out, error)

// AddTool registers a tool with its access. In a read-only server a Write
// tool is skipped. The input and output JSON schemas come from In and Out
// (go-sdk jsonschema tags). Annotations get ReadOnlyHint for Read tools.
func AddTool[In, Out any](server *Server, tool *mcp.Tool, access Access, handler Handler[In, Out]) {
	if access == Write && server.options.ReadOnly {
		return
	}
	if tool.Annotations == nil {
		tool.Annotations = &mcp.ToolAnnotations{}
	}
	if access == Read {
		tool.Annotations.ReadOnlyHint = true
	}
	server.mutex.Lock()
	server.access[tool.Name] = access
	server.mutex.Unlock()
	mcp.AddTool(server.sdk, tool, func(ctx context.Context, request *mcp.CallToolRequest, input In) (*mcp.CallToolResult, Out, error) {
		var zero Out
		principal, _ := mcpauth.PrincipalFromTokenInfo(request.Extra.TokenInfo)
		output, err := handler(ctx, Call{Principal: principal, Request: request}, input)
		if err != nil {
			toolError := toolErrorOf(err, access)
			if !isToolError(err) {
				server.options.Logger.Warn("tool failed",
					zap.String("tool", tool.Name), zap.String("error_code", string(toolError.Code)), zap.Error(err))
			}
			return errorResult(toolError), zero, nil
		}
		return nil, output, nil
	})
}

func (server *Server) toolAccess(name string) (Access, bool) {
	server.mutex.RLock()
	defer server.mutex.RUnlock()
	access, ok := server.access[name]
	return access, ok
}
