// Package logincode implements the login with a one-time code sent by email.
package logincode

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

var (
	// ErrInvalidCode is returned for a wrong, used or expired code and for an
	// unknown user: the answer doesn't tell which one it is.
	ErrInvalidCode = errors.New("invalid or expired login code")
	// ErrTooManyRequests is returned if too many codes were requested for the
	// email. It doesn't depend on whether the email is registered.
	ErrTooManyRequests = errors.New("too many login codes requested, try again later")
	// ErrInvalidEmail is returned for a malformed address.
	ErrInvalidEmail = errors.New("invalid email address")
)

// LoginCode is one request of a code. The code itself is stored as an HMAC.
type LoginCode struct {
	ID       uuid.UUID `gorm:"type:uuid;primaryKey"`
	Email    string    `gorm:"type:varchar(254);not null;index:idx_auth_login_code_email"`
	CodeHash []byte    `gorm:"not null"`
	Attempts int       `gorm:"not null;default:0"`

	CreatedAt  time.Time `gorm:"not null;index:idx_auth_login_code_created_at"`
	ExpiresAt  time.Time `gorm:"not null"`
	ConsumedAt *time.Time
}

// TableName returns the name in database
func (*LoginCode) TableName() string { return "auth_login_code" }

// Repository stores the requested codes.
type Repository interface {
	// Create stores the code and removes the ones created before the time.
	Create(ctx context.Context, code *LoginCode, removeBefore time.Time) error
	// CountSince returns the number of codes requested for the email.
	CountSince(ctx context.Context, email string, since time.Time) (int64, error)
	// Attempt atomically takes one attempt of an active code and returns it.
	// Returns nil if the code is unknown, used, expired or out of attempts.
	Attempt(ctx context.Context, id uuid.UUID, maxAttempts int, now time.Time) (*LoginCode, error)
	// AttemptsSince returns the number of attempts for all codes of the email.
	AttemptsSince(ctx context.Context, email string, since time.Time) (int64, error)
	// Consume marks the code as used. Returns false if it already was.
	Consume(ctx context.Context, id uuid.UUID, now time.Time) (bool, error)
}

// Usecase of the login by code.
type Usecase[TUser any] interface {
	// Request sends a new code to the email.
	Request(ctx context.Context, email string) (*LoginCode, error)
	// Verify checks the code and returns its user.
	Verify(ctx context.Context, id uuid.UUID, code string) (TUser, error)
}
