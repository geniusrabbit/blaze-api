// Package mcpauth decides who is calling the MCP server.
//
// The MCP server keeps no users, roles or tokens. A Verifier asks the API
// (a blaze-api service) about the bearer token the client sent and turns the
// answer into a Principal. TokenVerifier plugs a Verifier into the go-sdk
// bearer middleware (auth.RequireBearerToken), which answers 401 with the
// WWW-Authenticate challenge OAuth clients need.
package mcpauth

import (
	"fmt"
	"slices"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"

	"github.com/geniusrabbit/blaze-api/mcp/upstream"
)

// Scopes of a blaze-api credential (API key scopes, OAuth scopes).
const (
	ScopeRead  = "read"
	ScopeWrite = "write"
)

// Authorizer codes reported by blaze-api in currentCredential.authorizer.
const (
	AuthorizerAPIKey = "directtoken"
	AuthorizerOAuth2 = "oauth2"
	AuthorizerJWT    = "jwt"
	AuthorizerDev    = "devtoken"
)

// Principal is the verified caller.
type Principal struct {
	UserID    uint64
	AccountID uint64
	// Authorizer is the code of the API authorizer that accepted the
	// credential (AuthorizerAPIKey, AuthorizerOAuth2, ...).
	Authorizer string
	// Scopes limit what the credential may do. Nil means "not limited by
	// scopes" (a login token); the API still applies the role.
	Scopes []string
	// Audience of an OAuth access token (RFC 8707).
	Audience []string
	// ExpiresAt is when the credential itself expires; zero when unknown or never.
	ExpiresAt time.Time
	// Credential is what upstream calls send for this caller.
	Credential upstream.Credential
}

// HasScope reports whether the principal may use scope. A principal
// without scopes is not limited by them.
func (principal Principal) HasScope(scope string) bool {
	return principal.Scopes == nil || slices.Contains(principal.Scopes, scope)
}

// String never prints the credential. fmt does not call Credential.String
// on an unexported path, so the principal needs its own.
func (principal Principal) String() string {
	return fmt.Sprintf("principal(user=%d account=%d authorizer=%s)", principal.UserID, principal.AccountID, principal.Authorizer)
}

// GoString hides the credential from %#v.
func (principal Principal) GoString() string { return principal.String() }

// PrincipalFromTokenInfo returns the principal TokenVerifier stored in the
// go-sdk TokenInfo (request.Extra.TokenInfo in an MCP handler).
func PrincipalFromTokenInfo(info *sdkauth.TokenInfo) (Principal, bool) {
	if info == nil {
		return Principal{}, false
	}
	principal, ok := info.Extra[principalKeyName].(Principal)
	if !ok || principal.Credential.IsEmpty() {
		return Principal{}, false
	}
	return principal, true
}

// principalKeyName keys the principal in TokenInfo.Extra; Extra is a
// map[string]any, so the key is a string that callers have no reason to use.
const principalKeyName = "github.com/geniusrabbit/blaze-api/mcp/mcpauth.principal"
