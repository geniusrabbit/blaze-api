package directives

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/vektah/gqlparser/v2/gqlerror"
	"gorm.io/gorm"

	"github.com/geniusrabbit/blaze-api/pkg/acl"
	"github.com/geniusrabbit/blaze-api/pkg/context/session"
)

func TestErrorCode(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		want string
	}{
		{"authorization required", errAuthorizationRequired, ErrorCodeUnauthenticated},
		{"coded unauthenticated", codedError(ErrorCodeUnauthenticated, errAuthorizationRequired), ErrorCodeUnauthenticated},
		{"access forbidden", fmt.Errorf("user [update]: %w", errAccessForbidden), ErrorCodeForbidden},
		{"acl no permissions", acl.ErrNoPermissions.WithMessage("view"), ErrorCodeForbidden},
		{"API key session", session.ErrDirectTokenSessionForbidden, ErrorCodeForbidden},
		{"API key scope", NewAPIKeyScopeError(), APIKeyScopeErrorCode},
		{"not found", fmt.Errorf("get: %w", gorm.ErrRecordNotFound), ErrorCodeNotFound},
		{"other", errors.New("boom"), ""},
	}
	for _, tc := range cases {
		if got := ErrorCode(tc.err); got != tc.want {
			t.Errorf("%s: ErrorCode = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestCodedErrorKeepsTheChain(t *testing.T) {
	t.Parallel()

	err := error(codedError(ErrorCodeForbidden, fmt.Errorf("user [update]: %w", errAccessForbidden)))
	if !errors.Is(err, errAccessForbidden) {
		t.Fatalf("errors.Is lost the sentinel: %v", err)
	}
	if err.Error() == "" {
		t.Fatal("empty message")
	}
}

func TestErrorPresenterAddsCode(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	presented := ErrorPresenter(ctx, acl.ErrNoPermissions)
	if presented.Extensions["code"] != ErrorCodeForbidden {
		t.Fatalf("extensions = %v", presented.Extensions)
	}

	scope := ErrorPresenter(ctx, NewAPIKeyScopeError())
	if scope.Extensions["code"] != APIKeyScopeErrorCode || scope.Extensions["scope"] != session.CredentialScopeWrite {
		t.Fatalf("an existing code was replaced: %v", scope.Extensions)
	}

	plain := ErrorPresenter(ctx, &gqlerror.Error{Message: "boom"})
	if _, hasCode := plain.Extensions["code"]; hasCode {
		t.Fatalf("unknown error got a code: %v", plain.Extensions)
	}
}
