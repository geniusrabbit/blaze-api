package mcpkit_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/geniusrabbit/blaze-api/mcp/mcpauth"
	"github.com/geniusrabbit/blaze-api/mcp/mcpkit"
	"github.com/geniusrabbit/blaze-api/mcp/mcptest"
	"github.com/geniusrabbit/blaze-api/mcp/requestctx"
	"github.com/geniusrabbit/blaze-api/mcp/upstream"
)

type thingsOutput struct {
	Names []string `json:"names"`
}

type noteInput struct {
	Text string `json:"text"`
}

func buildServer(options mcpkit.Options) func(client *upstream.Client) *mcpkit.Server {
	return func(client *upstream.Client) *mcpkit.Server {
		server := mcpkit.NewServer(options)
		mcpkit.AddTool(server, &mcp.Tool{Name: "whoami", Description: "who"}, mcpkit.Read,
			func(ctx context.Context, call mcpkit.Call, _ struct{}) (map[string]any, error) {
				return map[string]any{"user_id": call.Principal.UserID, "account_id": call.Principal.AccountID}, nil
			})
		mcpkit.AddTool(server, &mcp.Tool{Name: "list_things", Description: "list"}, mcpkit.Read,
			func(ctx context.Context, call mcpkit.Call, _ struct{}) (thingsOutput, error) {
				var answer struct {
					Things []string `json:"things"`
				}
				if err := client.Query(ctx, "ListThings", "query ListThings { things }", nil, &answer); err != nil {
					return thingsOutput{}, err
				}
				return thingsOutput{Names: answer.Things}, nil
			})
		mcpkit.AddTool(server, &mcp.Tool{Name: "add_note", Description: "write"}, mcpkit.Write,
			func(ctx context.Context, call mcpkit.Call, input noteInput) (map[string]any, error) {
				var answer map[string]any
				if err := client.Query(ctx, "AddNote", "mutation AddNote { addNote }", nil, &answer); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true}, nil
			})
		mcpkit.AddTool(server, &mcp.Tool{Name: "explode", Description: "panics"}, mcpkit.Read,
			func(ctx context.Context, call mcpkit.Call, _ struct{}) (map[string]any, error) {
				panic("boom")
			})
		return server
	}
}

func callTool(t *testing.T, session *mcp.ClientSession, name string, arguments any) *mcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	return result
}

func text(result *mcp.CallToolResult) string {
	for _, content := range result.Content {
		if textContent, ok := content.(*mcp.TextContent); ok {
			return textContent.Text
		}
	}
	return ""
}

func toolNames(t *testing.T, session *mcp.ClientSession) []string {
	t.Helper()
	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	names := make([]string, 0, len(listed.Tools))
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestToolsFollowKeyScopes(t *testing.T) {
	t.Parallel()

	harness := mcptest.New(t, buildServer(mcpkit.Options{Name: "test", Version: "1"}))
	harness.Upstream.AddCredential("read-key", mcptest.Credential{UserID: 1, AccountID: 2, Scopes: []string{"READ"}})
	harness.Upstream.AddCredential("write-key", mcptest.Credential{UserID: 1, AccountID: 2, Scopes: []string{"READ", "WRITE"}})
	harness.Upstream.AddCredential("login-token", mcptest.Credential{UserID: 1, AccountID: 2, Authorizer: mcpauth.AuthorizerJWT})

	readSession := harness.Connect(t, "read-key")
	if names := strings.Join(toolNames(t, readSession), ","); strings.Contains(names, "add_note") {
		t.Fatalf("a read key lists the write tool: %s", names)
	}
	refused := callTool(t, readSession, "add_note", map[string]any{"text": "x"})
	if !refused.IsError || !strings.HasPrefix(text(refused), "error_code=permission_denied") {
		t.Fatalf("write tool with a read key: %v %q", refused.IsError, text(refused))
	}

	for _, token := range []string{"write-key", "login-token"} {
		if names := strings.Join(toolNames(t, harness.Connect(t, token)), ","); !strings.Contains(names, "add_note") {
			t.Fatalf("%s does not list the write tool: %s", token, names)
		}
	}
}

func TestWhoamiGetsThePrincipal(t *testing.T) {
	t.Parallel()

	harness := mcptest.New(t, buildServer(mcpkit.Options{Name: "test", Version: "1"}))
	harness.Upstream.AddCredential("key", mcptest.Credential{UserID: 7, AccountID: 9})
	result := callTool(t, harness.Connect(t, "key"), "whoami", map[string]any{})
	if result.IsError {
		t.Fatalf("whoami failed: %s", text(result))
	}
	var output map[string]uint64
	raw, _ := json.Marshal(result.StructuredContent)
	_ = json.Unmarshal(raw, &output)
	if output["user_id"] != 7 || output["account_id"] != 9 {
		t.Fatalf("output = %s", raw)
	}
}

func TestUpstreamGetsTheCallersCredential(t *testing.T) {
	t.Parallel()

	harness := mcptest.New(t, buildServer(mcpkit.Options{Name: "test", Version: "1"}))
	harness.Upstream.AddCredential("key", mcptest.Credential{UserID: 1, AccountID: 2})
	harness.Upstream.Handle("ListThings", func(call mcptest.UpstreamCall) mcptest.UpstreamAnswer {
		return mcptest.UpstreamAnswer{Data: map[string]any{"things": []string{"a", "b"}}}
	})
	result := callTool(t, harness.Connect(t, "key"), "list_things", map[string]any{})
	if result.IsError {
		t.Fatalf("list_things: %s", text(result))
	}
	for _, call := range harness.Upstream.Calls() {
		if call.Operation != "ListThings" {
			continue
		}
		if call.Token != "key" {
			t.Fatalf("upstream got token %q", call.Token)
		}
		if !requestctx.Valid(call.Header.Get(requestctx.Header)) {
			t.Fatalf("upstream got no request id: %q", call.Header.Get(requestctx.Header))
		}
		return
	}
	t.Fatal("ListThings never reached the API")
}

func TestUpstreamErrorsBecomeCodes(t *testing.T) {
	t.Parallel()

	harness := mcptest.New(t, buildServer(mcpkit.Options{Name: "test", Version: "1"}))
	harness.Upstream.AddCredential("key", mcptest.Credential{UserID: 1, AccountID: 2})
	session := harness.Connect(t, "key")

	harness.Upstream.Handle("ListThings", func(mcptest.UpstreamCall) mcptest.UpstreamAnswer {
		return mcptest.ErrorAnswer("FORBIDDEN", "thing [list]: access forbidden, internal detail")
	})
	forbidden := text(callTool(t, session, "list_things", map[string]any{}))
	if !strings.HasPrefix(forbidden, "error_code=permission_denied") || strings.Contains(forbidden, "internal detail") {
		t.Fatalf("forbidden: %q", forbidden)
	}

	harness.Upstream.Handle("ListThings", func(mcptest.UpstreamCall) mcptest.UpstreamAnswer {
		return mcptest.UpstreamAnswer{Status: http.StatusBadGateway, Data: nil}
	})
	if unavailable := text(callTool(t, session, "list_things", map[string]any{})); !strings.HasPrefix(unavailable, "error_code=upstream_unavailable") {
		t.Fatalf("unavailable read: %q", unavailable)
	}

	harness.Upstream.Handle("AddNote", func(mcptest.UpstreamCall) mcptest.UpstreamAnswer {
		return mcptest.UpstreamAnswer{Errors: []map[string]any{{"message": "internal system error"}}}
	})
	if unknown := text(callTool(t, session, "add_note", map[string]any{"text": "x"})); !strings.HasPrefix(unknown, "error_code=write_outcome_unknown") {
		t.Fatalf("failed write: %q", unknown)
	}
}

func TestPanicIsRecovered(t *testing.T) {
	t.Parallel()

	harness := mcptest.New(t, buildServer(mcpkit.Options{Name: "test", Version: "1"}))
	harness.Upstream.AddCredential("key", mcptest.Credential{UserID: 1, AccountID: 2})
	session := harness.Connect(t, "key")
	if result := callTool(t, session, "explode", map[string]any{}); !strings.HasPrefix(text(result), "error_code=upstream_unavailable") {
		t.Fatalf("panic: %q", text(result))
	}
	if result := callTool(t, session, "whoami", map[string]any{}); result.IsError {
		t.Fatalf("server is broken after a panic: %q", text(result))
	}
}

func TestReadOnlyServerDropsWriteTools(t *testing.T) {
	t.Parallel()

	harness := mcptest.New(t, buildServer(mcpkit.Options{Name: "test", Version: "1", ReadOnly: true}))
	harness.Upstream.AddCredential("key", mcptest.Credential{UserID: 1, AccountID: 2})
	if names := strings.Join(toolNames(t, harness.Connect(t, "key")), ","); strings.Contains(names, "add_note") {
		t.Fatalf("read-only server lists a write tool: %s", names)
	}
}

func TestInvalidTokenGets401(t *testing.T) {
	t.Parallel()

	harness := mcptest.New(t, buildServer(mcpkit.Options{Name: "test", Version: "1"}))
	response := post(t, harness.URL, "wrong", initializeBody)
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d", response.StatusCode)
	}
	noHeader, err := http.Post(harness.URL, "application/json", strings.NewReader(initializeBody))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = noHeader.Body.Close() }()
	if noHeader.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no bearer: status = %d", noHeader.StatusCode)
	}
}

func TestUpstreamOutageIsNot401(t *testing.T) {
	t.Parallel()

	harness := mcptest.New(t, buildServer(mcpkit.Options{Name: "test", Version: "1"}))
	harness.Upstream.Handle("MCPVerifyCredential", func(mcptest.UpstreamCall) mcptest.UpstreamAnswer {
		return mcptest.UpstreamAnswer{Status: http.StatusServiceUnavailable}
	})
	response := post(t, harness.URL, "key", initializeBody)
	defer func() { _ = response.Body.Close() }()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusInternalServerError || !strings.Contains(string(body), "verification unavailable") {
		t.Fatalf("status = %d, body = %q", response.StatusCode, body)
	}
	if strings.Contains(string(body), harness.Upstream.URL) {
		t.Fatal("the body leaks the upstream address")
	}
}

const initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`

func post(t *testing.T, url, token, body string) *http.Response {
	t.Helper()
	request, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}
