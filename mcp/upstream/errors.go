package upstream

import (
	"errors"
	"strings"

	"github.com/Khan/genqlient/graphql"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

// Kind is what a failed upstream call means for the caller. Tool errors
// (mcpkit) and token verification (mcpauth) are built on it.
type Kind string

const (
	// KindUnauthenticated: the credential is invalid, expired or revoked.
	KindUnauthenticated Kind = "unauthenticated"
	// KindPermissionDenied: valid credential, the role or the key scope does not allow it.
	KindPermissionDenied Kind = "permission_denied"
	// KindInvalidArgument: the API rejected the input.
	KindInvalidArgument Kind = "invalid_argument"
	// KindNotFound: the object does not exist or is not visible.
	KindNotFound Kind = "not_found"
	// KindUpstreamUnavailable: network error, timeout, HTTP 5xx or an
	// internal error of the API. The outcome of a write is unknown.
	KindUpstreamUnavailable Kind = "upstream_unavailable"
)

// GraphQL extensions.code values set by blaze-api (server/graphql/directives).
const (
	codeUnauthenticated = "UNAUTHENTICATED"
	codeForbidden       = "FORBIDDEN"
	codeAPIKeyScope     = "API_KEY_SCOPE"
	codeNotFound        = "NOT_FOUND"
	codeBadUserInput    = "BAD_USER_INPUT"
	codeValidation      = "GRAPHQL_VALIDATION_FAILED"
	codeParse           = "GRAPHQL_PARSE_FAILED"
)

// ErrMissingCredential: the context of an upstream call carries no
// credential. There is no fallback token on purpose.
var ErrMissingCredential = errors.New("upstream: no credential in the request context")

// Error is a failed upstream call. Its text never contains the upstream
// message (which may echo input or internals); the cause is kept for logs.
type Error struct {
	Kind      Kind
	Operation string
	// Code is the extensions.code of the GraphQL error, when there was one.
	Code  string
	cause error
}

func (upstreamError *Error) Error() string {
	return "upstream " + upstreamError.Operation + ": " + string(upstreamError.Kind)
}

// Unwrap returns the original error (for logs, never for callers).
func (upstreamError *Error) Unwrap() error { return upstreamError.cause }

// KindOf returns the kind of err; an error that is not an *Error is
// KindUpstreamUnavailable.
func KindOf(err error) Kind {
	if err == nil {
		return ""
	}
	var upstreamError *Error
	if errors.As(err, &upstreamError) {
		return upstreamError.Kind
	}
	return KindUpstreamUnavailable
}

// IsSchemaMismatch reports whether the API rejected the query itself (a field
// it does not have), for example an older API without currentCredential.
func IsSchemaMismatch(err error) bool {
	var upstreamError *Error
	if !errors.As(err, &upstreamError) {
		return false
	}
	return upstreamError.Code == codeValidation || upstreamError.Code == codeParse
}

func classify(operation string, err error) *Error {
	kind, code := kindOf(err)
	return &Error{Kind: kind, Operation: operation, Code: code, cause: err}
}

func kindOf(err error) (Kind, string) {
	var httpError *graphql.HTTPError
	if errors.As(err, &httpError) {
		switch {
		case httpError.StatusCode == 401:
			return KindUnauthenticated, ""
		case httpError.StatusCode >= 500:
			return KindUpstreamUnavailable, ""
		}
		// gqlgen answers 422 to a query the schema rejects; the errors
		// carry GRAPHQL_VALIDATION_FAILED.
		if len(httpError.Response.Errors) > 0 {
			if _, code := kindOfList(httpError.Response.Errors); code == codeValidation || code == codeParse {
				return KindInvalidArgument, code
			}
		}
		return KindUpstreamUnavailable, ""
	}
	var errorList gqlerror.List
	if errors.As(err, &errorList) {
		return kindOfList(errorList)
	}
	var single *gqlerror.Error
	if errors.As(err, &single) {
		return kindOfGraphQLError(single)
	}
	return KindUpstreamUnavailable, ""
}

// kindOfList gives several errors one kind: unauthenticated wins (the
// credential is dead whatever else failed); otherwise the kind they all
// share; otherwise upstream_unavailable.
func kindOfList(errorList gqlerror.List) (Kind, string) {
	if len(errorList) == 0 {
		return KindUpstreamUnavailable, ""
	}
	firstKind, firstCode := kindOfGraphQLError(errorList[0])
	same := true
	for _, graphqlError := range errorList {
		kind, code := kindOfGraphQLError(graphqlError)
		if kind == KindUnauthenticated {
			return kind, code
		}
		if kind != firstKind {
			same = false
		}
	}
	if !same {
		return KindUpstreamUnavailable, ""
	}
	return firstKind, firstCode
}

func kindOfGraphQLError(graphqlError *gqlerror.Error) (Kind, string) {
	if graphqlError == nil {
		return KindUpstreamUnavailable, ""
	}
	code, _ := graphqlError.Extensions["code"].(string)
	switch code {
	case codeUnauthenticated:
		return KindUnauthenticated, code
	case codeForbidden, codeAPIKeyScope:
		return KindPermissionDenied, code
	case codeNotFound:
		return KindNotFound, code
	case codeBadUserInput:
		return KindInvalidArgument, code
	case codeValidation, codeParse:
		return KindInvalidArgument, code
	}
	return kindOfMessage(graphqlError.Message), code
}

// kindOfMessage reads the messages of a blaze-api that predates
// extensions.code. It is an allow-list: anything unknown is unavailable.
func kindOfMessage(message string) Kind {
	lower := strings.ToLower(message)
	switch {
	case strings.Contains(lower, "authorization required"):
		return KindUnauthenticated
	case strings.Contains(lower, "access forbidden"),
		strings.Contains(lower, "no permissions"),
		strings.Contains(lower, "not allowed for api key sessions"):
		return KindPermissionDenied
	case strings.Contains(lower, "record not found"):
		return KindNotFound
	}
	return KindUpstreamUnavailable
}
