package directives

import (
	"context"
	"database/sql"
	"errors"

	"github.com/99designs/gqlgen/graphql"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"gorm.io/gorm"

	"github.com/geniusrabbit/blaze-api/pkg/acl"
	"github.com/geniusrabbit/blaze-api/pkg/context/session"
)

// ErrorCodeNotFound: the requested object does not exist or is not visible.
const ErrorCodeNotFound = "NOT_FOUND"

// ErrorPresenter is a gqlgen error presenter that adds extensions.code to
// the errors resolvers return without one (ACL refusals, API key
// restrictions, not found). Errors that already carry a code keep it.
//
//	srv.SetErrorPresenter(directives.ErrorPresenter)
func ErrorPresenter(ctx context.Context, err error) *gqlerror.Error {
	presented := graphql.DefaultErrorPresenter(ctx, err)
	if presented == nil {
		return nil
	}
	if _, hasCode := presented.Extensions["code"]; hasCode {
		return presented
	}
	if code := ErrorCode(err); code != "" {
		if presented.Extensions == nil {
			presented.Extensions = map[string]any{}
		}
		presented.Extensions["code"] = code
	}
	return presented
}

// ErrorCode returns the machine-readable code for the known error kinds,
// or "" for an error of another kind.
func ErrorCode(err error) string {
	var gqlErr *gqlerror.Error
	if errors.As(err, &gqlErr) {
		if code, ok := gqlErr.Extensions["code"].(string); ok && code != "" {
			return code
		}
	}
	switch {
	case errors.Is(err, errAuthorizationRequired):
		return ErrorCodeUnauthenticated
	case errors.Is(err, errAccessForbidden),
		errors.Is(err, acl.ErrNoPermissions),
		errors.Is(err, session.ErrDirectTokenSessionForbidden):
		return ErrorCodeForbidden
	case errors.Is(err, gorm.ErrRecordNotFound), errors.Is(err, sql.ErrNoRows):
		return ErrorCodeNotFound
	}
	return ""
}
