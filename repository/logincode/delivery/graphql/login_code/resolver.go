// Package logincodegraphql provides the login by an emailed code as a schema
// extension: include login_code/login_code.graphql to turn it on.
package logincodegraphql

import (
	"context"

	"github.com/google/uuid"

	"github.com/geniusrabbit/blaze-api/repository/account"
	accountlogin "github.com/geniusrabbit/blaze-api/repository/account/delivery/graphql/account_login"
	"github.com/geniusrabbit/blaze-api/repository/logincode"
	"github.com/geniusrabbit/blaze-api/repository/user"
	gqlmodels "github.com/geniusrabbit/blaze-api/server/graphql/models"
)

// Resolver of the login code mutations.
type Resolver[TUser user.Model, TAccount account.Model] struct {
	codes    logincode.Usecase[TUser]
	sessions *accountlogin.SessionIssuer[TUser, TAccount]
}

// New login code resolver.
func New[TUser user.Model, TAccount account.Model](
	codes logincode.Usecase[TUser],
	sessions *accountlogin.SessionIssuer[TUser, TAccount],
) *Resolver[TUser, TAccount] {
	return &Resolver[TUser, TAccount]{codes: codes, sessions: sessions}
}

// RequestLoginCode resolves mutation { requestLoginCode(email) }.
func (r *Resolver[TUser, TAccount]) RequestLoginCode(ctx context.Context, email string) (*gqlmodels.LoginCodeChallenge, error) {
	code, err := r.codes.Request(ctx, email)
	if err != nil {
		return nil, err
	}
	return &gqlmodels.LoginCodeChallenge{ChallengeID: code.ID, ExpiresAt: code.ExpiresAt.UTC()}, nil
}

// LoginByCode resolves mutation { loginByCode(challengeID, code, accountID) }.
func (r *Resolver[TUser, TAccount]) LoginByCode(ctx context.Context, challengeID uuid.UUID, code string, accountID *uint64) (*gqlmodels.SessionToken, error) {
	userObj, err := r.codes.Verify(ctx, challengeID, code)
	if err != nil {
		return nil, err
	}
	var accID uint64
	if accountID != nil {
		accID = *accountID
	}
	return r.sessions.IssueSession(ctx, userObj, accID)
}
