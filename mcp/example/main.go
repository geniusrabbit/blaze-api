// Command example is a minimal MCP server for a blaze-api service: one read
// tool (whoami) and one write tool (echo_note, as a stand-in for a
// mutation). It shows the whole wiring; a real server adds its own tools.
//
//	API_GRAPHQL_URL=https://api.example.com/graphql \
//	MCP_RESOURCE=https://mcp.example.com/mcp \
//	MCP_AUTHORIZATION_SERVER=https://api.example.com \
//	go run ./example
package main

import (
	"context"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/zap"

	"github.com/geniusrabbit/blaze-api/mcp/mcpauth"
	"github.com/geniusrabbit/blaze-api/mcp/mcphttp"
	"github.com/geniusrabbit/blaze-api/mcp/mcpkit"
	"github.com/geniusrabbit/blaze-api/mcp/upstream"
)

func main() {
	logger, _ := zap.NewProduction()
	defer func() { _ = logger.Sync() }()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, logger); err != nil {
		logger.Fatal("MCP server stopped", zap.Error(err))
	}
}

func run(ctx context.Context, logger *zap.Logger) error {
	registry := prometheus.NewRegistry()
	resource := os.Getenv("MCP_RESOURCE")
	var authorizationServers []string
	if issuer := os.Getenv("MCP_AUTHORIZATION_SERVER"); issuer != "" {
		authorizationServers = []string{issuer}
	}

	// Construction order: cache, then the client with the cache's evict
	// function, then the verifier.
	cache := mcpauth.NewCache(mcpauth.CacheOptions{})
	client, err := upstream.New(upstream.Options{
		Endpoint:          os.Getenv("API_GRAPHQL_URL"),
		UserAgent:         "example-mcp/1.0",
		OnUnauthenticated: cache.Evict,
	})
	if err != nil {
		return err
	}
	verifier, err := mcpauth.NewBlazeVerifier(mcpauth.BlazeVerifierOptions{
		Client:         client,
		Cache:          cache,
		Resource:       resource,
		LegacyFallback: len(authorizationServers) == 0,
		Logger:         logger,
	})
	if err != nil {
		return err
	}

	server := NewServer(client, mcpkit.Options{
		Name:         "example",
		Version:      "1.0.0",
		Instructions: "Tools of the Example service. Call example_whoami first.",
		ReadOnly:     strings.EqualFold(os.Getenv("MCP_READ_ONLY"), "true"),
		Logger:       logger,
		Registerer:   registry,
	})

	httpServer, err := mcphttp.New(mcphttp.Options{
		Listen:               envOr("MCP_LISTEN", ":8080"),
		MCP:                  server.Handler(),
		Verifier:             mcpauth.TokenVerifier(verifier),
		Resource:             resource,
		AuthorizationServers: authorizationServers,
		ResourceName:         "Example",
		ToolTimeout:          server.ToolTimeout(),
		Logger:               logger,
	})
	if err != nil {
		return err
	}
	return httpServer.Run(ctx)
}

// WhoamiOutput is the answer of example_whoami.
type WhoamiOutput struct {
	UserID    uint64   `json:"user_id"`
	AccountID uint64   `json:"account_id"`
	Scopes    []string `json:"scopes,omitempty" jsonschema:"null when the credential is not limited by scopes"`
}

// NoteInput is the input of example_echo_note.
type NoteInput struct {
	Text string `json:"text" jsonschema:"the note text"`
}

// NoteOutput is the answer of example_echo_note.
type NoteOutput struct {
	Text string `json:"text"`
}

// NewServer registers the example tools.
func NewServer(client *upstream.Client, options mcpkit.Options) *mcpkit.Server {
	server := mcpkit.NewServer(options)

	mcpkit.AddTool(server, &mcp.Tool{
		Name:        "example_whoami",
		Description: "Who the connected user is: user id, account id and what the credential allows.",
	}, mcpkit.Read, func(ctx context.Context, call mcpkit.Call, _ struct{}) (WhoamiOutput, error) {
		// A real tool calls the API here with client (the caller's own
		// credential is already in ctx); the principal is enough for whoami.
		_ = client
		return WhoamiOutput{
			UserID:    call.Principal.UserID,
			AccountID: call.Principal.AccountID,
			Scopes:    call.Principal.Scopes,
		}, nil
	})

	mcpkit.AddTool(server, &mcp.Tool{
		Name:        "example_echo_note",
		Description: "Stand-in for a write tool: needs the write scope.",
	}, mcpkit.Write, func(ctx context.Context, call mcpkit.Call, input NoteInput) (NoteOutput, error) {
		if strings.TrimSpace(input.Text) == "" {
			return NoteOutput{}, mcpkit.InvalidArgument("text must not be empty.")
		}
		return NoteOutput(input), nil
	})
	return server
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
