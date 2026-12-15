package mcphttp_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/geniusrabbit/blaze-api/mcp/mcpkit"
	"github.com/geniusrabbit/blaze-api/mcp/mcptest"
	"github.com/geniusrabbit/blaze-api/mcp/upstream"
)

func emptyServer(*upstream.Client) *mcpkit.Server {
	return mcpkit.NewServer(mcpkit.Options{Name: "test", Version: "1"})
}

func TestOAuthDiscovery(t *testing.T) {
	t.Parallel()

	harness := mcptest.New(t, emptyServer, mcptest.Options{
		Resource:             "https://mcp.example.com/mcp",
		AuthorizationServers: []string{"https://api.example.com"},
	})

	response, err := http.Post(harness.URL, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	challenge := response.Header.Get("WWW-Authenticate")
	if response.StatusCode != http.StatusUnauthorized ||
		!strings.Contains(challenge, `resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("status = %d, WWW-Authenticate = %q", response.StatusCode, challenge)
	}

	for _, path := range []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-protected-resource"} {
		metadataResponse, err := http.Get(harness.HTTP.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		var metadata struct {
			Resource             string   `json:"resource"`
			AuthorizationServers []string `json:"authorization_servers"`
			ScopesSupported      []string `json:"scopes_supported"`
		}
		_ = json.NewDecoder(metadataResponse.Body).Decode(&metadata)
		_ = metadataResponse.Body.Close()
		if metadataResponse.StatusCode != http.StatusOK || metadata.Resource != "https://mcp.example.com/mcp" ||
			len(metadata.AuthorizationServers) != 1 || len(metadata.ScopesSupported) != 2 {
			t.Fatalf("%s: status = %d, metadata = %+v", path, metadataResponse.StatusCode, metadata)
		}
	}
}

func TestAPIKeyOnlyServesNoOAuthMetadata(t *testing.T) {
	t.Parallel()

	harness := mcptest.New(t, emptyServer)
	response, err := http.Get(harness.HTTP.URL + "/.well-known/oauth-protected-resource")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d", response.StatusCode)
	}
}

func TestProbesAndRequestID(t *testing.T) {
	t.Parallel()

	harness := mcptest.New(t, emptyServer)
	for _, path := range []string{"/health", "/healthcheck", "/readiness"} {
		response, err := http.Get(harness.HTTP.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusOK || response.Header.Get("X-Request-ID") == "" {
			t.Fatalf("%s: status = %d", path, response.StatusCode)
		}
	}
	request, _ := http.NewRequest(http.MethodGet, harness.HTTP.URL+"/health", nil)
	request.Header.Set("X-Request-ID", "abc-123")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.Header.Get("X-Request-ID") != "abc-123" {
		t.Fatalf("inbound id not kept: %q", response.Header.Get("X-Request-ID"))
	}
}
