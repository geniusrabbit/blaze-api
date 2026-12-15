package mcpauth

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/geniusrabbit/blaze-api/mcp/requestctx"
	"github.com/geniusrabbit/blaze-api/mcp/upstream"
)

// MaxTokenBytes: a longer bearer is rejected without asking the API.
const MaxTokenBytes = 4096

// DefaultVerifyTimeout bounds one verification request to the API.
const DefaultVerifyTimeout = 5 * time.Second

// BlazeVerifierOptions configure BlazeVerifier.
type BlazeVerifierOptions struct {
	// Client calls the API. Required.
	Client *upstream.Client
	// Cache of verification results. Nil disables caching (every request
	// asks the API).
	Cache *Cache
	// Resource is the canonical URL of this MCP server, exactly as clients
	// enter it (e.g. https://mcp.example.com/mcp). An OAuth access token is
	// accepted only when its audience contains it (RFC 8707). Empty means
	// OAuth access tokens are refused.
	Resource string
	// AllowedAuthorizers limits which kinds of credential are accepted, by
	// authorizer code (AuthorizerAPIKey, AuthorizerOAuth2, ...). Nil accepts
	// every kind the API accepts.
	AllowedAuthorizers []string
	// LegacyFallback verifies through currentUser/currentAccount when the
	// API does not have currentCredential yet (an older blaze-api). Such a
	// principal has no authorizer, audience or expiry, so OAuth audience
	// checks cannot run: leave it off when OAuth is enabled.
	LegacyFallback bool
	// Exchange, when set, turns an accepted credential into the one used
	// upstream (e.g. an RFC 8693 token exchange of an OAuth token issued
	// for this server). Nil sends the caller's own token.
	Exchange func(ctx context.Context, principal Principal, token string) (upstream.Credential, error)
	// Timeout of one verification request. Default 5s.
	Timeout time.Duration
	// Logger for verification failures (never logs the token).
	Logger *zap.Logger
	// Observe, if set, is called with each outcome: "valid", "invalid",
	// "unavailable", "cache_valid" or "cache_invalid" (metrics).
	Observe func(outcome string)
}

// BlazeVerifier verifies a bearer token by asking the blaze-api service who
// it belongs to (the currentCredential query), with the token itself. Any
// credential the API accepts works: API keys, OAuth access tokens and login
// tokens, subject to AllowedAuthorizers and the audience check.
type BlazeVerifier struct {
	options BlazeVerifierOptions
}

// NewBlazeVerifier returns a verifier; options.Client is required.
func NewBlazeVerifier(options BlazeVerifierOptions) (*BlazeVerifier, error) {
	if options.Client == nil {
		return nil, errors.New("mcpauth: BlazeVerifierOptions.Client is required")
	}
	if options.Timeout <= 0 {
		options.Timeout = DefaultVerifyTimeout
	}
	if options.Logger == nil {
		options.Logger = zap.NewNop()
	}
	if options.Resource != "" {
		options.Resource = CanonicalResource(options.Resource)
	}
	return &BlazeVerifier{options: options}, nil
}

const queryCurrentCredential = `query MCPVerifyCredential {
  currentCredential { userID accountID authorizer scopes expiresAt audience }
}`

const queryLegacyIdentity = `query MCPVerifyLegacyIdentity {
  currentUser { userID }
  currentAccount { accountID }
}`

const queryLegacyScopes = `query MCPVerifyLegacyScopes {
  currentSession { scopes }
}`

// Verify implements Verifier.
func (verifier *BlazeVerifier) Verify(ctx context.Context, token string) (Principal, error) {
	if token == "" || len(token) > MaxTokenBytes {
		verifier.observe("invalid")
		return Principal{}, ErrInvalidToken
	}
	credential := upstream.NewCredential(token)
	fingerprint := credential.Fingerprint()
	switch principal, state := verifier.options.Cache.lookup(fingerprint); state {
	case cacheValid:
		verifier.observe("cache_valid")
		return principal, nil
	case cacheInvalid:
		verifier.observe("cache_invalid")
		return Principal{}, ErrInvalidToken
	}

	ctx, cancel := context.WithTimeout(upstream.WithCredential(ctx, credential), verifier.options.Timeout)
	defer cancel()

	principal, err := verifier.ask(ctx)
	if err == nil {
		err = verifier.accept(&principal)
	}
	switch {
	case errors.Is(err, ErrInvalidToken):
		verifier.options.Cache.storeInvalid(fingerprint)
		verifier.observe("invalid")
		return Principal{}, ErrInvalidToken
	case err != nil:
		verifier.options.Logger.Warn("token verification unavailable",
			zap.String("request_id", requestctx.RequestID(ctx)), zap.Error(err))
		verifier.observe("unavailable")
		return Principal{}, ErrUnavailable
	}

	principal.Credential = credential
	if verifier.options.Exchange != nil {
		exchanged, err := verifier.options.Exchange(ctx, principal, token)
		if err != nil {
			verifier.options.Logger.Warn("credential exchange failed",
				zap.String("request_id", requestctx.RequestID(ctx)), zap.Error(err))
			verifier.observe("unavailable")
			return Principal{}, ErrUnavailable
		}
		principal.Credential = exchanged
	}
	verifier.options.Cache.storeValid(fingerprint, principal)
	verifier.observe("valid")
	return principal, nil
}

// ask returns the principal, ErrInvalidToken, or another error (unavailable).
func (verifier *BlazeVerifier) ask(ctx context.Context) (Principal, error) {
	var answer struct {
		CurrentCredential *struct {
			UserID     flexibleID `json:"userID"`
			AccountID  flexibleID `json:"accountID"`
			Authorizer string     `json:"authorizer"`
			Scopes     []string   `json:"scopes"`
			ExpiresAt  *time.Time `json:"expiresAt"`
			Audience   []string   `json:"audience"`
		} `json:"currentCredential"`
	}
	err := verifier.options.Client.Query(ctx, "MCPVerifyCredential", queryCurrentCredential, nil, &answer)
	if err != nil {
		if upstream.IsSchemaMismatch(err) && verifier.options.LegacyFallback {
			return verifier.askLegacy(ctx)
		}
		if upstream.KindOf(err) == upstream.KindUnauthenticated {
			return Principal{}, ErrInvalidToken
		}
		return Principal{}, err
	}
	current := answer.CurrentCredential
	if current == nil || current.AccountID == 0 {
		return Principal{}, errors.New("currentCredential answered without an account")
	}
	principal := Principal{
		UserID:     uint64(current.UserID),
		AccountID:  uint64(current.AccountID),
		Authorizer: current.Authorizer,
		Scopes:     lowerScopes(current.Scopes),
		Audience:   current.Audience,
	}
	if current.ExpiresAt != nil {
		principal.ExpiresAt = *current.ExpiresAt
	}
	return principal, nil
}

// askLegacy verifies with the queries every blaze-api has. They need
// permissions: a permission error still proves the token is valid (the
// API answers "authorization required" to an invalid one).
func (verifier *BlazeVerifier) askLegacy(ctx context.Context) (Principal, error) {
	var answer struct {
		CurrentUser *struct {
			UserID flexibleID `json:"userID"`
		} `json:"currentUser"`
		CurrentAccount *struct {
			AccountID flexibleID `json:"accountID"`
		} `json:"currentAccount"`
	}
	err := verifier.options.Client.Query(ctx, "MCPVerifyLegacyIdentity", queryLegacyIdentity, nil, &answer)
	switch upstream.KindOf(err) {
	case "", upstream.KindPermissionDenied:
	case upstream.KindUnauthenticated:
		return Principal{}, ErrInvalidToken
	default:
		return Principal{}, err
	}
	var principal Principal
	if answer.CurrentUser != nil {
		principal.UserID = uint64(answer.CurrentUser.UserID)
	}
	if answer.CurrentAccount != nil {
		principal.AccountID = uint64(answer.CurrentAccount.AccountID)
	}
	if err == nil && principal.AccountID == 0 {
		// An anonymous session answers with empty ids and no error.
		return Principal{}, ErrInvalidToken
	}
	var scopes struct {
		CurrentSession *struct {
			Scopes []string `json:"scopes"`
		} `json:"currentSession"`
	}
	// Best effort: the API enforces the scopes anyway, the MCP server uses
	// them only to hide tools the key cannot call.
	if verifier.options.Client.Query(ctx, "MCPVerifyLegacyScopes", queryLegacyScopes, nil, &scopes) == nil && scopes.CurrentSession != nil {
		principal.Scopes = lowerScopes(scopes.CurrentSession.Scopes)
	}
	return principal, nil
}

func (verifier *BlazeVerifier) accept(principal *Principal) error {
	if allowed := verifier.options.AllowedAuthorizers; allowed != nil && !slices.Contains(allowed, principal.Authorizer) {
		return ErrInvalidToken
	}
	if !principal.ExpiresAt.IsZero() && !time.Now().Before(principal.ExpiresAt) {
		return ErrInvalidToken
	}
	// RFC 8707 / MCP authorization: an OAuth access token must have been
	// issued for this server. Other credentials (API keys) carry no audience.
	if principal.Authorizer == AuthorizerOAuth2 || len(principal.Audience) > 0 {
		if verifier.options.Resource == "" || !audienceContains(principal.Audience, verifier.options.Resource) {
			return ErrInvalidToken
		}
	}
	return nil
}

func (verifier *BlazeVerifier) observe(outcome string) {
	if verifier.options.Observe != nil {
		verifier.options.Observe(outcome)
	}
}

func audienceContains(audience []string, resource string) bool {
	for _, item := range audience {
		if CanonicalResource(item) == resource {
			return true
		}
	}
	return false
}

// CanonicalResource normalises a resource URL for comparison: lowercase
// scheme and host, no fragment, no trailing slash (MCP authorization,
// "Canonical Server URI").
func CanonicalResource(resource string) string {
	parsed, err := url.Parse(strings.TrimSpace(resource))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return strings.TrimRight(strings.TrimSpace(resource), "/")
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	parsed.Host = strings.ToLower(parsed.Host)
	parsed.Fragment = ""
	parsed.RawFragment = ""
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.RawPath = ""
	return parsed.String()
}

func lowerScopes(scopes []string) []string {
	if scopes == nil {
		return nil
	}
	lowered := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		lowered = append(lowered, strings.ToLower(scope))
	}
	return lowered
}

// flexibleID reads an ID64 written as a JSON number or a string.
type flexibleID uint64

func (id *flexibleID) UnmarshalJSON(data []byte) error {
	data = bytes.Trim(bytes.TrimSpace(data), `"`)
	if len(data) == 0 || string(data) == "null" {
		*id = 0
		return nil
	}
	value, err := strconv.ParseUint(string(data), 10, 64)
	if err != nil {
		return err
	}
	*id = flexibleID(value)
	return nil
}
