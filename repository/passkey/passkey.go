// Package passkey implements the login with passkeys (WebAuthn).
package passkey

import (
	"context"
	"errors"
	"time"

	"github.com/geniusrabbit/gosql/v2"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
)

var (
	// ErrInvalidPasskey is returned if a login or a registration is not
	// confirmed. The reason is in the log.
	ErrInvalidPasskey = errors.New("the passkey is not confirmed")
	// ErrTooManyPasskeys is returned when the user reached the limit.
	ErrTooManyPasskeys = errors.New("too many passkeys, delete one first")
	// ErrSessionNotAllowed is returned to sessions that must not manage
	// passkeys: API keys and third-party OAuth clients.
	ErrSessionNotAllowed = errors.New("log in to manage passkeys")
)

// Passkey is a registered credential of a user.
type Passkey struct {
	ID     uint64 `gorm:"primaryKey"`
	UserID uint64 `gorm:"not null;index:idx_auth_passkey_user_id"`
	Name   string `gorm:"type:varchar(255);not null"`

	// UserHandle is the random identifier of the user for authenticators, the
	// same for all passkeys of the user.
	UserHandle   []byte `gorm:"not null" historylog:"-"`
	CredentialID []byte `gorm:"not null;uniqueIndex:idx_auth_passkey_credential_id" historylog:"-"`
	// Credential has the public key and the state of the authenticator.
	Credential gosql.JSON[webauthn.Credential] `gorm:"type:jsonb;not null" historylog:"-"`

	CreatedAt  time.Time `gorm:"not null"`
	LastUsedAt *time.Time
}

// TableName returns the name in database
func (*Passkey) TableName() string { return "auth_passkey" }

// Kinds of ceremonies.
const (
	KindRegistration = "registration"
	KindLogin        = "login"
)

// Challenge is the server side state of a started ceremony.
type Challenge struct {
	ID     uuid.UUID                        `gorm:"type:uuid;primaryKey"`
	Kind   string                           `gorm:"type:varchar(32);not null"`
	UserID uint64                           `gorm:"not null"` // 0 for a login
	Data   gosql.JSON[webauthn.SessionData] `gorm:"type:jsonb;not null" historylog:"-"`

	CreatedAt time.Time `gorm:"not null"`
	ExpiresAt time.Time `gorm:"not null;index:idx_auth_passkey_challenge_expires_at"`
}

// TableName returns the name in database
func (*Challenge) TableName() string { return "auth_passkey_challenge" }

// Repository stores passkeys and started ceremonies.
type Repository interface {
	ListByUser(ctx context.Context, userID uint64) ([]*Passkey, error)
	// GetByCredentialID returns nil if there is no such passkey.
	GetByCredentialID(ctx context.Context, credentialID []byte) (*Passkey, error)
	Create(ctx context.Context, passkey *Passkey) error
	// UpdateUsage stores the credential state and the time after a login.
	UpdateUsage(ctx context.Context, passkey *Passkey) error
	// Delete removes the passkey of the user.
	Delete(ctx context.Context, userID, id uint64) error

	// CreateChallenge stores the challenge and removes the expired ones.
	CreateChallenge(ctx context.Context, challenge *Challenge) error
	// TakeChallenge removes the challenge and returns it: it works only once.
	// Returns nil if it is unknown, expired or of another kind or user.
	TakeChallenge(ctx context.Context, id uuid.UUID, kind string, userID uint64, now time.Time) (*Challenge, error)
}

// Ceremony is what the client passes to navigator.credentials.
type Ceremony struct {
	ChallengeID uuid.UUID
	// Options for navigator.credentials.create or get: {"publicKey": {...}}
	Options any
}

// Usecase of passkeys. Management works for the user of the session.
type Usecase[TUser any] interface {
	BeginRegistration(ctx context.Context) (*Ceremony, error)
	FinishRegistration(ctx context.Context, challengeID uuid.UUID, response []byte, name string) (*Passkey, error)
	List(ctx context.Context) ([]*Passkey, error)
	Delete(ctx context.Context, id uint64) error

	BeginLogin(ctx context.Context) (*Ceremony, error)
	FinishLogin(ctx context.Context, challengeID uuid.UUID, response []byte) (TUser, error)
}
