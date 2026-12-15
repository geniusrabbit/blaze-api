// Package account_credential serves the currentCredential query.
//
// Opt in by adding the schema to the service's gqlgen.yml:
//
//	schema:
//	  - <blaze-api>/repository/account/delivery/graphql/account_credential/*.graphql
//
// and calling CurrentCredential from the generated resolver:
//
//	func (r *queryResolver) CurrentCredential(ctx context.Context) (*models.CurrentCredential, error) {
//		return account_credential.CurrentCredential(ctx)
//	}
package account_credential

import (
	"context"
	"errors"

	"github.com/vektah/gqlparser/v2/gqlerror"

	"github.com/geniusrabbit/blaze-api/pkg/context/session"
	datgql "github.com/geniusrabbit/blaze-api/repository/directaccesstoken/delivery/graphql"
	"github.com/geniusrabbit/blaze-api/server/graphql/directives"
	gqlmodels "github.com/geniusrabbit/blaze-api/server/graphql/models"
)

var errAuthorizationRequired = errors.New("authorization required")

// CurrentCredential returns what the session knows about its credential.
// An anonymous session gets the UNAUTHENTICATED error, so a resource server
// can tell an invalid token from a valid one without parsing messages.
func CurrentCredential(ctx context.Context) (*gqlmodels.CurrentCredential, error) {
	accountID := session.AccountID(ctx)
	authorizerCode := session.AuthorizerCode(ctx)
	if accountID == 0 || authorizerCode == "" {
		return nil, &gqlerror.Error{
			Err:        errAuthorizationRequired,
			Message:    errAuthorizationRequired.Error(),
			Extensions: map[string]any{"code": directives.ErrorCodeUnauthenticated},
		}
	}
	credential := &gqlmodels.CurrentCredential{
		UserID:     session.UserID(ctx),
		AccountID:  accountID,
		Authorizer: authorizerCode,
		Audience:   session.CredentialAudience(ctx),
	}
	if scopes, ok := session.CredentialScopes(ctx); ok {
		credential.Scopes = datgql.ScopesToGraphQL(scopes)
	}
	if expiresAt, ok := session.CredentialExpiresAt(ctx); ok {
		credential.ExpiresAt = &expiresAt
	}
	return credential, nil
}
