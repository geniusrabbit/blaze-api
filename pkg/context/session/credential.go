package session

import (
	"context"
	"slices"
	"time"
)

// SetCredentialExpiresAt records when the credential that authenticated the
// request expires. The first value wins, like the scopes; a zero time is
// ignored and means "unknown or never".
func SetCredentialExpiresAt(ctx context.Context, expiresAt time.Time) {
	holder, _ := ctx.Value(ctxCredentialScopesKey).(*credentialScopeHolder)
	if holder == nil || expiresAt.IsZero() {
		return
	}
	holder.mutex.Lock()
	defer holder.mutex.Unlock()
	if holder.expiresAt.IsZero() {
		holder.expiresAt = expiresAt
	}
}

// CredentialExpiresAt returns when the credential of the request expires.
// The second value is false when the expiry is unknown or the credential
// never expires.
func CredentialExpiresAt(ctx context.Context) (time.Time, bool) {
	holder, _ := ctx.Value(ctxCredentialScopesKey).(*credentialScopeHolder)
	if holder == nil {
		return time.Time{}, false
	}
	holder.mutex.RLock()
	defer holder.mutex.RUnlock()
	return holder.expiresAt, !holder.expiresAt.IsZero()
}

// SetCredentialAudience records the audience (RFC 8707 resource indicators)
// the credential was issued for. Only OAuth access tokens carry one.
// The first call wins.
func SetCredentialAudience(ctx context.Context, audience []string) {
	holder, _ := ctx.Value(ctxCredentialScopesKey).(*credentialScopeHolder)
	if holder == nil || len(audience) == 0 {
		return
	}
	holder.mutex.Lock()
	defer holder.mutex.Unlock()
	if holder.audience == nil {
		holder.audience = slices.Clone(audience)
	}
}

// CredentialAudience returns the audience of the credential, nil when the
// credential is not bound to an audience.
func CredentialAudience(ctx context.Context) []string {
	holder, _ := ctx.Value(ctxCredentialScopesKey).(*credentialScopeHolder)
	if holder == nil {
		return nil
	}
	holder.mutex.RLock()
	defer holder.mutex.RUnlock()
	return slices.Clone(holder.audience)
}
