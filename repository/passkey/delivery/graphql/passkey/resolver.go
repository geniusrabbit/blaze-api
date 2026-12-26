// Package passkeygraphql provides passkeys as a schema extension: include
// passkey/passkey.graphql to turn them on.
package passkeygraphql

import (
	"context"
	"encoding/json"

	"github.com/demdxx/xtypes"
	"github.com/google/uuid"

	"github.com/geniusrabbit/blaze-api/pkg/requestid"
	"github.com/geniusrabbit/blaze-api/repository/account"
	accountlogin "github.com/geniusrabbit/blaze-api/repository/account/delivery/graphql/account_login"
	"github.com/geniusrabbit/blaze-api/repository/passkey"
	"github.com/geniusrabbit/blaze-api/repository/user"
	gqlmodels "github.com/geniusrabbit/blaze-api/server/graphql/models"
	"github.com/geniusrabbit/blaze-api/server/graphql/types"
)

// Resolver of the passkey queries and mutations.
type Resolver[TUser user.Model, TAccount account.Model] struct {
	passkeys passkey.Usecase[TUser]
	sessions *accountlogin.SessionIssuer[TUser, TAccount]
}

// New passkey resolver.
func New[TUser user.Model, TAccount account.Model](
	passkeys passkey.Usecase[TUser],
	sessions *accountlogin.SessionIssuer[TUser, TAccount],
) *Resolver[TUser, TAccount] {
	return &Resolver[TUser, TAccount]{passkeys: passkeys, sessions: sessions}
}

// ListMyPasskeys resolves query { listMyPasskeys }.
func (r *Resolver[TUser, TAccount]) ListMyPasskeys(ctx context.Context) ([]*gqlmodels.Passkey, error) {
	list, err := r.passkeys.List(ctx)
	if err != nil {
		return nil, err
	}
	return xtypes.SliceApply(list, fromPasskey), nil
}

// BeginPasskeyRegistration resolves mutation { beginPasskeyRegistration }.
func (r *Resolver[TUser, TAccount]) BeginPasskeyRegistration(ctx context.Context) (*gqlmodels.PasskeyCeremony, error) {
	return fromCeremony(r.passkeys.BeginRegistration(ctx))
}

// FinishPasskeyRegistration resolves mutation { finishPasskeyRegistration(...) }.
func (r *Resolver[TUser, TAccount]) FinishPasskeyRegistration(ctx context.Context, challengeID uuid.UUID, response types.JSON, name *string) (*gqlmodels.Passkey, error) {
	data, err := json.Marshal(response.Value())
	if err != nil {
		return nil, err
	}
	var title string
	if name != nil {
		title = *name
	}
	item, err := r.passkeys.FinishRegistration(ctx, challengeID, data, title)
	if err != nil {
		return nil, err
	}
	return fromPasskey(item), nil
}

// DeleteMyPasskey resolves mutation { deleteMyPasskey(ID) }.
func (r *Resolver[TUser, TAccount]) DeleteMyPasskey(ctx context.Context, id uint64) (*gqlmodels.StatusResponse, error) {
	if err := r.passkeys.Delete(ctx, id); err != nil {
		return nil, err
	}
	return &gqlmodels.StatusResponse{
		ClientMutationID: requestid.Get(ctx),
		Status:           gqlmodels.ResponseStatusSuccess,
	}, nil
}

// BeginPasskeyLogin resolves mutation { beginPasskeyLogin }.
func (r *Resolver[TUser, TAccount]) BeginPasskeyLogin(ctx context.Context) (*gqlmodels.PasskeyCeremony, error) {
	return fromCeremony(r.passkeys.BeginLogin(ctx))
}

// FinishPasskeyLogin resolves mutation { finishPasskeyLogin(...) }.
func (r *Resolver[TUser, TAccount]) FinishPasskeyLogin(ctx context.Context, challengeID uuid.UUID, response types.JSON, accountID *uint64) (*gqlmodels.SessionToken, error) {
	data, err := json.Marshal(response.Value())
	if err != nil {
		return nil, err
	}
	userObj, err := r.passkeys.FinishLogin(ctx, challengeID, data)
	if err != nil {
		return nil, err
	}
	var accID uint64
	if accountID != nil {
		accID = *accountID
	}
	return r.sessions.IssueSession(ctx, userObj, accID)
}

func fromPasskey(item *passkey.Passkey) *gqlmodels.Passkey {
	return &gqlmodels.Passkey{
		ID:         item.ID,
		Name:       item.Name,
		CreatedAt:  item.CreatedAt,
		LastUsedAt: item.LastUsedAt,
	}
}

func fromCeremony(ceremony *passkey.Ceremony, err error) (*gqlmodels.PasskeyCeremony, error) {
	if err != nil {
		return nil, err
	}
	options, err := types.JSONFrom(ceremony.Options)
	if err != nil {
		return nil, err
	}
	return &gqlmodels.PasskeyCeremony{ChallengeID: ceremony.ChallengeID, Options: *options}, nil
}
