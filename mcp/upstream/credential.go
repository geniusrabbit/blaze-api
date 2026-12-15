package upstream

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
)

const redacted = "[redacted]"

// Credential is the bearer the MCP server sends to the API on behalf of the
// caller. Its value is hidden from fmt (%v, %+v, %#v print "[redacted]"),
// so it can't end up in a log by accident. Only the HTTP transport of this
// package reads the value.
type Credential struct {
	value string
}

// NewCredential wraps a bearer value.
func NewCredential(value string) Credential {
	return Credential{value: value}
}

// String hides the value.
func (credential Credential) String() string { return redacted }

// GoString hides the value from %#v.
func (credential Credential) GoString() string { return redacted }

// IsEmpty reports whether there is no value.
func (credential Credential) IsEmpty() bool { return credential.value == "" }

// Fingerprint is the SHA-256 of the value in hex: a cache key that does not
// reveal the credential. Never log it either.
func (credential Credential) Fingerprint() string {
	sum := sha256.Sum256([]byte(credential.value))
	return hex.EncodeToString(sum[:])
}

func (credential Credential) reveal() string { return credential.value }

var credentialKey = &struct{ name string }{"upstream_credential"}

// WithCredential returns a context whose upstream calls use credential.
// The MCP middleware (mcpkit) calls it with the verified principal's
// credential before a tool handler runs.
func WithCredential(ctx context.Context, credential Credential) context.Context {
	return context.WithValue(ctx, credentialKey, credential)
}

func credentialFrom(ctx context.Context) (Credential, bool) {
	credential, ok := ctx.Value(credentialKey).(Credential)
	return credential, ok && !credential.IsEmpty()
}
