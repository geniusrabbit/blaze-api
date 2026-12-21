package account_credential

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vektah/gqlparser/v2/gqlerror"

	"github.com/geniusrabbit/blaze-api/pkg/context/session"
	"github.com/geniusrabbit/blaze-api/pkg/permissions"
	"github.com/geniusrabbit/blaze-api/repository/account"
	accountModels "github.com/geniusrabbit/blaze-api/repository/account/models"
	"github.com/geniusrabbit/blaze-api/repository/user/testutil"
	"github.com/geniusrabbit/blaze-api/server/graphql/directives"
	gqlmodels "github.com/geniusrabbit/blaze-api/server/graphql/models"
)

type testAccount struct {
	accountModels.AccountBase
}

func (a *testAccount) NewWithIDs(id uint64, adminUserIDs ...uint64) account.Model {
	accountObject := &testAccount{}
	accountObject.SetID(id)
	accountObject.ExtendAdminUsers(adminUserIDs...)
	return accountObject
}

func authenticated(authorizerCode string) context.Context {
	accountObject := &testAccount{}
	accountObject.SetID(9)
	ctx := session.WithUserAccount(context.Background(), testutil.Stub(7), accountObject)
	ctx = session.WithCredentialScopeHolder(ctx)
	return session.WithAuthorizerCode(ctx, authorizerCode)
}

func TestCurrentCredentialAPIKey(t *testing.T) {
	t.Parallel()

	ctx := authenticated(session.AuthorizerCodeDirectToken)
	expiresAt := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	session.SetCredentialScopes(ctx, []string{"read"})
	session.SetCredentialExpiresAt(ctx, expiresAt)

	credential, err := CurrentCredential(ctx)
	if err != nil {
		t.Fatalf("current credential: %v", err)
	}
	if credential.UserID != 7 || credential.AccountID != 9 || credential.Authorizer != session.AuthorizerCodeDirectToken {
		t.Fatalf("credential = %+v", credential)
	}
	if len(credential.Scopes) != 1 || credential.Scopes[0] != gqlmodels.DirectAccessTokenScopeRead {
		t.Fatalf("scopes = %v", credential.Scopes)
	}
	if credential.ExpiresAt == nil || !credential.ExpiresAt.Equal(expiresAt) {
		t.Fatalf("expiresAt = %v", credential.ExpiresAt)
	}
	if credential.Audience != nil {
		t.Fatalf("audience = %v, want nil for an API key", credential.Audience)
	}
}

func TestCurrentCredentialOAuthAudience(t *testing.T) {
	t.Parallel()

	ctx := authenticated("oauth2")
	session.SetCredentialAudience(ctx, []string{"https://mcp.example.com/mcp"})

	credential, err := CurrentCredential(ctx)
	if err != nil {
		t.Fatalf("current credential: %v", err)
	}
	if credential.Scopes != nil {
		t.Fatalf("scopes = %v, want nil", credential.Scopes)
	}
	if len(credential.Audience) != 1 || credential.Audience[0] != "https://mcp.example.com/mcp" {
		t.Fatalf("audience = %v", credential.Audience)
	}
}

func TestCurrentCredentialAnonymous(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	ctx = session.WithAnonymousUserAccount(permissions.WithManager(ctx, permissions.NewTestManager(ctx)))
	_, err := CurrentCredential(ctx)
	var gqlErr *gqlerror.Error
	if !errors.As(err, &gqlErr) || gqlErr.Extensions["code"] != directives.ErrorCodeUnauthenticated {
		t.Fatalf("err = %v, want the %s code", err, directives.ErrorCodeUnauthenticated)
	}
}
