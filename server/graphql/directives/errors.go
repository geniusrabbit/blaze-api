package directives

import (
	"errors"

	"github.com/vektah/gqlparser/v2/gqlerror"

	"github.com/geniusrabbit/blaze-api/pkg/context/session"
)

// Machine-readable error codes in extensions.code of a GraphQL error.
// Clients (the MCP server, SDKs) branch on the code, never on the message:
// messages are for people and may change.
const (
	// ErrorCodeUnauthenticated: no valid credential, or the session is anonymous.
	ErrorCodeUnauthenticated = "UNAUTHENTICATED"
	// ErrorCodeForbidden: the credential is valid but its role does not allow the operation.
	ErrorCodeForbidden = "FORBIDDEN"
	// APIKeyScopeErrorCode: the API key lacks the scope (read/write) the operation needs.
	APIKeyScopeErrorCode = "API_KEY_SCOPE"
)

var (
	ErrValueIsNil       = errors.New("value is nil")
	ErrValueIsEmpty     = errors.New("value is empty")
	ErrValueOutOfRange  = errors.New("value is out of range")
	ErrValueIsNotNumber = errors.New("value is not a number")
)

// NewAPIKeyScopeError returns the refusal for an API key without the write scope.
func NewAPIKeyScopeError() *gqlerror.Error {
	return &gqlerror.Error{
		Message: "the API key lacks the " + session.CredentialScopeWrite + " scope: access forbidden",
		Extensions: map[string]any{
			"code":  APIKeyScopeErrorCode,
			"scope": session.CredentialScopeWrite,
		},
	}
}

// codedError keeps err in the chain (errors.Is still matches it) and adds
// the machine-readable code to the GraphQL error extensions.
func codedError(code string, err error) *gqlerror.Error {
	return &gqlerror.Error{
		Err:        err,
		Message:    err.Error(),
		Extensions: map[string]any{"code": code},
	}
}
