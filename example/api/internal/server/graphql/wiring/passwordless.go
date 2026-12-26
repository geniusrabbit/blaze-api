package wiring

import (
	"context"
	"errors"

	"github.com/google/uuid"

	gqlmodels "github.com/geniusrabbit/blaze-api/server/graphql/models"
	"github.com/geniusrabbit/blaze-api/server/graphql/types"
)

var errPasskeysDisabled = errors.New("passkeys are not configured")

// LoginCodeHandler handles the login by an emailed code.
type LoginCodeHandler interface {
	RequestLoginCode(ctx context.Context, email string) (*gqlmodels.LoginCodeChallenge, error)
	LoginByCode(ctx context.Context, challengeID uuid.UUID, code string, accountID *uint64) (*gqlmodels.SessionToken, error)
}

// PasskeyHandler handles the login by passkeys and their management.
type PasskeyHandler interface {
	ListMyPasskeys(ctx context.Context) ([]*gqlmodels.Passkey, error)
	BeginPasskeyRegistration(ctx context.Context) (*gqlmodels.PasskeyCeremony, error)
	FinishPasskeyRegistration(ctx context.Context, challengeID uuid.UUID, response types.JSON, name *string) (*gqlmodels.Passkey, error)
	DeleteMyPasskey(ctx context.Context, id uint64) (*gqlmodels.StatusResponse, error)
	BeginPasskeyLogin(ctx context.Context) (*gqlmodels.PasskeyCeremony, error)
	FinishPasskeyLogin(ctx context.Context, challengeID uuid.UUID, response types.JSON, accountID *uint64) (*gqlmodels.SessionToken, error)
}

// WithPasswordlessHandlers sets the login by code and by passkeys. A nil
// passkey handler leaves passkeys turned off.
func WithPasswordlessHandlers(codes LoginCodeHandler, passkeys PasskeyHandler) Option {
	return func(cfg *OptionsConfig) {
		if passkeys == nil {
			passkeys = disabledPasskeys{}
		}
		cfg.LoginCodeHandler = codes
		cfg.PasskeyHandler = passkeys
	}
}

type disabledPasskeys struct{}

func (disabledPasskeys) ListMyPasskeys(context.Context) ([]*gqlmodels.Passkey, error) {
	return nil, errPasskeysDisabled
}

func (disabledPasskeys) BeginPasskeyRegistration(context.Context) (*gqlmodels.PasskeyCeremony, error) {
	return nil, errPasskeysDisabled
}

func (disabledPasskeys) FinishPasskeyRegistration(context.Context, uuid.UUID, types.JSON, *string) (*gqlmodels.Passkey, error) {
	return nil, errPasskeysDisabled
}

func (disabledPasskeys) DeleteMyPasskey(context.Context, uint64) (*gqlmodels.StatusResponse, error) {
	return nil, errPasskeysDisabled
}

func (disabledPasskeys) BeginPasskeyLogin(context.Context) (*gqlmodels.PasskeyCeremony, error) {
	return nil, errPasskeysDisabled
}

func (disabledPasskeys) FinishPasskeyLogin(context.Context, uuid.UUID, types.JSON, *uint64) (*gqlmodels.SessionToken, error) {
	return nil, errPasskeysDisabled
}
