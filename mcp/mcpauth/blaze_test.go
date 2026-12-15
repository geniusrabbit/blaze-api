package mcpauth_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/geniusrabbit/blaze-api/mcp/mcpauth"
	"github.com/geniusrabbit/blaze-api/mcp/mcptest"
	"github.com/geniusrabbit/blaze-api/mcp/upstream"
)

const resource = "https://mcp.example.com/mcp"

func newVerifier(t *testing.T, fake *mcptest.Upstream, options mcpauth.BlazeVerifierOptions) *mcpauth.BlazeVerifier {
	t.Helper()
	client, err := upstream.New(upstream.Options{Endpoint: fake.Endpoint(), OnUnauthenticated: options.Cache.Evict})
	if err != nil {
		t.Fatal(err)
	}
	options.Client = client
	verifier, err := mcpauth.NewBlazeVerifier(options)
	if err != nil {
		t.Fatal(err)
	}
	return verifier
}

func TestOAuthTokenNeedsThisServerAsAudience(t *testing.T) {
	t.Parallel()

	fake := mcptest.NewUpstream(t)
	fake.AddCredential("for-us", mcptest.Credential{UserID: 1, AccountID: 2, Authorizer: mcpauth.AuthorizerOAuth2, Audience: []string{"HTTPS://MCP.example.com/mcp/"}})
	fake.AddCredential("for-other", mcptest.Credential{UserID: 1, AccountID: 2, Authorizer: mcpauth.AuthorizerOAuth2, Audience: []string{"https://other.example.com/mcp"}})
	fake.AddCredential("no-audience", mcptest.Credential{UserID: 1, AccountID: 2, Authorizer: mcpauth.AuthorizerOAuth2})
	fake.AddCredential("api-key", mcptest.Credential{UserID: 1, AccountID: 2})
	verifier := newVerifier(t, fake, mcpauth.BlazeVerifierOptions{Resource: resource})

	ctx := context.Background()
	if _, err := verifier.Verify(ctx, "for-us"); err != nil {
		t.Fatalf("token issued for this server: %v", err)
	}
	for _, token := range []string{"for-other", "no-audience", "unknown"} {
		if _, err := verifier.Verify(ctx, token); !errors.Is(err, mcpauth.ErrInvalidToken) {
			t.Fatalf("%s: err = %v, want invalid", token, err)
		}
	}
	if _, err := verifier.Verify(ctx, "api-key"); err != nil {
		t.Fatalf("API key: %v", err)
	}

	noResource := newVerifier(t, fake, mcpauth.BlazeVerifierOptions{})
	if _, err := noResource.Verify(ctx, "for-us"); !errors.Is(err, mcpauth.ErrInvalidToken) {
		t.Fatalf("OAuth without a configured resource: err = %v", err)
	}
}

func TestAllowedAuthorizersAndExpiry(t *testing.T) {
	t.Parallel()

	past := time.Now().Add(-time.Minute)
	fake := mcptest.NewUpstream(t)
	fake.AddCredential("dev", mcptest.Credential{UserID: 1, AccountID: 2, Authorizer: mcpauth.AuthorizerDev})
	fake.AddCredential("expired", mcptest.Credential{UserID: 1, AccountID: 2, ExpiresAt: &past})
	fake.AddCredential("key", mcptest.Credential{UserID: 1, AccountID: 2, Scopes: []string{"READ", "WRITE"}})
	verifier := newVerifier(t, fake, mcpauth.BlazeVerifierOptions{AllowedAuthorizers: []string{mcpauth.AuthorizerAPIKey}})

	ctx := context.Background()
	for _, token := range []string{"dev", "expired"} {
		if _, err := verifier.Verify(ctx, token); !errors.Is(err, mcpauth.ErrInvalidToken) {
			t.Fatalf("%s: err = %v", token, err)
		}
	}
	principal, err := verifier.Verify(ctx, "key")
	if err != nil {
		t.Fatal(err)
	}
	if !principal.HasScope(mcpauth.ScopeWrite) || strings.Join(principal.Scopes, ",") != "read,write" {
		t.Fatalf("scopes = %v", principal.Scopes)
	}
}

func TestUnavailableIsNotInvalid(t *testing.T) {
	t.Parallel()

	fake := mcptest.NewUpstream(t)
	fake.Handle("MCPVerifyCredential", func(mcptest.UpstreamCall) mcptest.UpstreamAnswer {
		return mcptest.UpstreamAnswer{Errors: []map[string]any{{"message": "internal system error"}}}
	})
	verifier := newVerifier(t, fake, mcpauth.BlazeVerifierOptions{})
	if _, err := verifier.Verify(context.Background(), "key"); !errors.Is(err, mcpauth.ErrUnavailable) {
		t.Fatalf("err = %v, want unavailable", err)
	}
}

func TestLegacyFallback(t *testing.T) {
	t.Parallel()

	fake := mcptest.NewUpstream(t)
	// An older API: currentCredential does not exist.
	fake.Handle("MCPVerifyCredential", func(mcptest.UpstreamCall) mcptest.UpstreamAnswer {
		answer := mcptest.ErrorAnswer("GRAPHQL_VALIDATION_FAILED", `Cannot query field "currentCredential" on type "Query".`)
		answer.Status = 422
		return answer
	})
	fake.Handle("MCPVerifyLegacyIdentity", func(call mcptest.UpstreamCall) mcptest.UpstreamAnswer {
		switch call.Token {
		case "key":
			return mcptest.UpstreamAnswer{Data: map[string]any{
				"currentUser":    map[string]any{"userID": 5},
				"currentAccount": map[string]any{"accountID": "6"},
			}}
		case "no-view-permission":
			return mcptest.UpstreamAnswer{Errors: []map[string]any{{"message": "user [view]: access forbidden"}}}
		}
		return mcptest.UpstreamAnswer{Errors: []map[string]any{{"message": "no correct account: authorization required"}}}
	})
	fake.Handle("MCPVerifyLegacyScopes", func(mcptest.UpstreamCall) mcptest.UpstreamAnswer {
		return mcptest.UpstreamAnswer{Data: map[string]any{"currentSession": map[string]any{"scopes": []string{"READ"}}}}
	})
	verifier := newVerifier(t, fake, mcpauth.BlazeVerifierOptions{LegacyFallback: true})

	ctx := context.Background()
	principal, err := verifier.Verify(ctx, "key")
	if err != nil {
		t.Fatal(err)
	}
	if principal.UserID != 5 || principal.AccountID != 6 || principal.HasScope(mcpauth.ScopeWrite) {
		t.Fatalf("principal = %v, scopes = %v", principal, principal.Scopes)
	}
	if _, err := verifier.Verify(ctx, "no-view-permission"); err != nil {
		t.Fatalf("a permission error proves the token: %v", err)
	}
	if _, err := verifier.Verify(ctx, "wrong"); !errors.Is(err, mcpauth.ErrInvalidToken) {
		t.Fatalf("wrong: err = %v", err)
	}

	strict := newVerifier(t, fake, mcpauth.BlazeVerifierOptions{})
	if _, err := strict.Verify(ctx, "key"); !errors.Is(err, mcpauth.ErrUnavailable) {
		t.Fatalf("without the fallback: err = %v", err)
	}
}

func TestCacheAndEviction(t *testing.T) {
	t.Parallel()

	fake := mcptest.NewUpstream(t)
	fake.AddCredential("key", mcptest.Credential{UserID: 1, AccountID: 2})
	now := time.Now()
	cache := mcpauth.NewCache(mcpauth.CacheOptions{Clock: func() time.Time { return now }})
	verifier := newVerifier(t, fake, mcpauth.BlazeVerifierOptions{Cache: cache})

	ctx := context.Background()
	principal, err := verifier.Verify(ctx, "key")
	if err != nil {
		t.Fatal(err)
	}
	fake.RevokeCredential("key")
	if _, err := verifier.Verify(ctx, "key"); err != nil {
		t.Fatalf("cached token: %v", err)
	}
	cache.Evict(principal.Credential)
	if _, err := verifier.Verify(ctx, "key"); !errors.Is(err, mcpauth.ErrInvalidToken) {
		t.Fatalf("evicted and revoked: err = %v", err)
	}
	calls := len(fake.Calls())
	if _, err := verifier.Verify(ctx, "key"); !errors.Is(err, mcpauth.ErrInvalidToken) || len(fake.Calls()) != calls {
		t.Fatalf("an invalid token is not cached: err = %v", err)
	}
}

func TestTokenLimits(t *testing.T) {
	t.Parallel()

	fake := mcptest.NewUpstream(t)
	verifier := newVerifier(t, fake, mcpauth.BlazeVerifierOptions{})
	for _, token := range []string{"", strings.Repeat("a", mcpauth.MaxTokenBytes+1)} {
		if _, err := verifier.Verify(context.Background(), token); !errors.Is(err, mcpauth.ErrInvalidToken) {
			t.Fatalf("len %d: err = %v", len(token), err)
		}
	}
	if len(fake.Calls()) != 0 {
		t.Fatal("the API was asked about a token that can't be valid")
	}
}

func TestNothingPrintsTheCredential(t *testing.T) {
	t.Parallel()

	principal := mcpauth.Principal{UserID: 1, AccountID: 2, Credential: upstream.NewCredential("secret-token")}
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		if printed := fmt.Sprintf(format, principal); strings.Contains(printed, "secret-token") {
			t.Fatalf("%s prints the token: %s", format, printed)
		}
		if printed := fmt.Sprintf(format, principal.Credential); strings.Contains(printed, "secret-token") {
			t.Fatalf("%s prints the credential: %s", format, printed)
		}
	}
}

func TestCanonicalResource(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"HTTPS://MCP.Example.com/mcp/": "https://mcp.example.com/mcp",
		"https://mcp.example.com":      "https://mcp.example.com",
		"https://mcp.example.com/#x":   "https://mcp.example.com",
	}
	for input, want := range cases {
		if got := mcpauth.CanonicalResource(input); got != want {
			t.Errorf("%s: %s, want %s", input, got, want)
		}
	}
}
