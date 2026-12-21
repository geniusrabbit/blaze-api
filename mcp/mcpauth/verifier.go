package mcpauth

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
)

// ErrInvalidToken: the token is unknown, expired, revoked or not issued for
// this server. The HTTP layer answers 401, and clients drop the token.
var ErrInvalidToken = sdkauth.ErrInvalidToken

// ErrUnavailable: the token could not be checked (the API is down). The HTTP
// layer answers 500 with this fixed text. It is never a 401, so an outage
// does not log every client out.
var ErrUnavailable = errors.New("verification unavailable")

// Verifier checks a bearer token and returns its principal. It returns
// ErrInvalidToken or ErrUnavailable, never another error: the go-sdk writes
// the error text into the HTTP response.
type Verifier interface {
	Verify(ctx context.Context, token string) (Principal, error)
}

// VerifierFunc adapts a function to Verifier.
type VerifierFunc func(ctx context.Context, token string) (Principal, error)

// Verify calls the function.
func (function VerifierFunc) Verify(ctx context.Context, token string) (Principal, error) {
	return function(ctx, token)
}

// DefaultTokenLifetime bounds how long the go-sdk treats a verified token as
// valid within one request; the cache decides how often the API is asked.
const DefaultTokenLifetime = time.Minute

// TokenVerifier adapts a Verifier to the go-sdk bearer middleware. The
// principal travels in TokenInfo.Extra (PrincipalFromTokenInfo); TokenInfo
// is new for every request and never shared.
func TokenVerifier(verifier Verifier) sdkauth.TokenVerifier {
	return func(ctx context.Context, token string, _ *http.Request) (*sdkauth.TokenInfo, error) {
		principal, err := verifier.Verify(ctx, token)
		switch {
		case errors.Is(err, ErrInvalidToken):
			return nil, ErrInvalidToken
		case err != nil:
			return nil, ErrUnavailable
		}
		expiration := time.Now().Add(DefaultTokenLifetime)
		if !principal.ExpiresAt.IsZero() && principal.ExpiresAt.Before(expiration) {
			expiration = principal.ExpiresAt
		}
		return &sdkauth.TokenInfo{
			Scopes:     append([]string(nil), principal.Scopes...),
			Expiration: expiration,
			UserID:     strconv.FormatUint(principal.UserID, 10) + ":" + strconv.FormatUint(principal.AccountID, 10),
			Extra:      map[string]any{principalKeyName: principal},
		}, nil
	}
}

// Chain tries verifiers in order: the first that does not answer
// ErrInvalidToken decides. Use it to accept, for example, OAuth tokens of an
// external authorization server and API keys of the API on one endpoint.
func Chain(verifiers ...Verifier) Verifier {
	return VerifierFunc(func(ctx context.Context, token string) (Principal, error) {
		for _, verifier := range verifiers {
			principal, err := verifier.Verify(ctx, token)
			if errors.Is(err, ErrInvalidToken) {
				continue
			}
			return principal, err
		}
		return Principal{}, ErrInvalidToken
	})
}
