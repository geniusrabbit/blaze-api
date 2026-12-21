// Package requestctx carries the request id through the MCP server: the
// HTTP layer (mcphttp) puts it into the context, the upstream client sends
// it as X-Request-ID and log lines carry it.
package requestctx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"regexp"
)

// Header is the HTTP header that carries the request id in and out.
const Header = "X-Request-ID"

var (
	ctxKey  = &struct{ name string }{"request_id"}
	validID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

// WithRequestID returns a context that carries id.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxKey, id)
}

// RequestID returns the request id of ctx, or "".
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(ctxKey).(string)
	return id
}

// Valid reports whether an inbound id may be reused: short, no spaces or
// control characters, so it is safe in logs and headers.
func Valid(id string) bool {
	return validID.MatchString(id)
}

// New returns a random request id.
func New() string {
	var buffer [16]byte
	_, _ = rand.Read(buffer[:])
	return hex.EncodeToString(buffer[:])
}
