// Package usecase implements the login by an emailed code.
package usecase

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
	"net/mail"
	"strings"
	"time"

	"github.com/demdxx/gocast/v2"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/geniusrabbit/blaze-api/pkg/context/ctxlogger"
	"github.com/geniusrabbit/blaze-api/pkg/messanger"
	"github.com/geniusrabbit/blaze-api/repository/logincode"
	"github.com/geniusrabbit/blaze-api/repository/user"
)

// MessageName is the name of the messanger template with the code.
// Variables: email, code, expires_at.
const MessageName = "user.login-code"

const (
	defaultTTL         = 10 * time.Minute
	defaultMaxAttempts = 5
	defaultMaxPerHour  = 5

	minSecretLength = 32
	limitWindow     = time.Hour
	keepRows        = 24 * time.Hour
	sendTimeout     = 30 * time.Second
	secretLabel     = "blaze-api/logincode"
)

var (
	errSecretTooShort       = errors.New("logincode: the secret must have at least 32 bytes")
	errMessangerNotEnabled  = errors.New("login codes are not available: the messanger is not configured")
	errEmailRepositoryIsNil = errors.New("logincode: the email repository is required")
)

// Config of the login by code.
type Config[T user.EmailCapableModel] struct {
	Codes logincode.Repository
	Users user.EmailRepository[T]
	// Provision creates the user of a new email after the code is confirmed.
	// Without it only existing users can log in.
	Provision func(ctx context.Context, email string) (T, error)
	// Secret keys the hashes of the codes, at least 32 bytes.
	Secret []byte
	// TTL of a code, 10 minutes by default.
	TTL time.Duration
	// MaxAttempts to enter one code, 5 by default.
	MaxAttempts int
	// MaxPerHour codes for one email, 5 by default. All codes of the hour
	// together accept MaxAttempts * MaxPerHour attempts.
	MaxPerHour int
}

// Usecase of the login by code.
type Usecase[T user.EmailCapableModel] struct {
	conf Config[T]
	key  []byte
}

// New login code usecase.
func New[T user.EmailCapableModel](conf Config[T]) (*Usecase[T], error) {
	if len(conf.Secret) < minSecretLength {
		return nil, errSecretTooShort
	}
	if conf.Users == nil || conf.Codes == nil {
		return nil, errEmailRepositoryIsNil
	}
	conf.TTL = gocast.Or(conf.TTL, defaultTTL)
	conf.MaxAttempts = gocast.Or(conf.MaxAttempts, defaultMaxAttempts)
	conf.MaxPerHour = gocast.Or(conf.MaxPerHour, defaultMaxPerHour)

	// Separate key: the secret may be shared, e.g. with the JWT provider
	mac := hmac.New(sha256.New, conf.Secret)
	_, _ = mac.Write([]byte(secretLabel))
	return &Usecase[T]{conf: conf, key: mac.Sum(nil)}, nil
}

// Request sends a new code to the email. The answer is the same for a
// registered and an unknown email, and the message is sent in background, so
// that neither the answer nor its timing tells whether the email has a user.
func (u *Usecase[T]) Request(ctx context.Context, email string) (*logincode.LoginCode, error) {
	email, err := normalizeEmail(email)
	if err != nil {
		return nil, err
	}
	sender := messanger.Get(ctx)
	if !sender.IsEnabled() {
		return nil, errMessangerNotEnabled
	}

	now := time.Now()
	count, err := u.conf.Codes.CountSince(ctx, email, now.Add(-limitWindow))
	if err != nil {
		return nil, err
	}
	if count >= int64(u.conf.MaxPerHour) {
		return nil, logincode.ErrTooManyRequests
	}

	code, err := newCode()
	if err != nil {
		return nil, err
	}
	item := &logincode.LoginCode{
		ID:        uuid.New(),
		Email:     email,
		CreatedAt: now,
		ExpiresAt: now.Add(u.conf.TTL),
	}
	item.CodeHash = u.hash(item.ID, code)
	if err := u.conf.Codes.Create(ctx, item, now.Add(-keepRows)); err != nil {
		return nil, err
	}

	allowed := u.conf.Provision != nil
	if !allowed {
		userObj, err := u.conf.Users.GetByEmail(ctx, email)
		if err != nil {
			return nil, err
		}
		allowed = !gocast.IsNil(userObj) && userObj.GetID() != 0
	}
	if allowed {
		go u.send(context.WithoutCancel(ctx), sender, item, code)
	}
	return item, nil
}

func (u *Usecase[T]) send(ctx context.Context, sender messanger.Messanger, item *logincode.LoginCode, code string) {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	err := sender.Send(ctx, MessageName, []string{item.Email}, map[string]any{
		"email":      item.Email,
		"code":       code,
		"expires_at": item.ExpiresAt,
	})
	if err != nil {
		ctxlogger.Get(ctx).Error("Error sending login code",
			zap.String("msgname", MessageName), zap.Error(err))
	}
}

// Verify checks the code and returns its user. A code works once.
func (u *Usecase[T]) Verify(ctx context.Context, id uuid.UUID, code string) (T, error) {
	var (
		zero T
		now  = time.Now()
	)
	// The attempt is counted before the comparison, so that parallel requests
	// can't get more of them
	item, err := u.conf.Codes.Attempt(ctx, id, u.conf.MaxAttempts, now)
	if err != nil {
		return zero, err
	}
	if item == nil {
		return zero, logincode.ErrInvalidCode
	}
	attempts, err := u.conf.Codes.AttemptsSince(ctx, item.Email, now.Add(-limitWindow))
	if err != nil {
		return zero, err
	}
	if attempts > int64(u.conf.MaxAttempts*u.conf.MaxPerHour) {
		return zero, logincode.ErrInvalidCode
	}
	if !hmac.Equal(item.CodeHash, u.hash(item.ID, strings.TrimSpace(code))) {
		return zero, logincode.ErrInvalidCode
	}
	if ok, err := u.conf.Codes.Consume(ctx, item.ID, now); err != nil {
		return zero, err
	} else if !ok {
		return zero, logincode.ErrInvalidCode
	}

	userObj, err := u.conf.Users.GetByEmail(ctx, item.Email)
	if err != nil {
		return zero, err
	}
	if !gocast.IsNil(userObj) && userObj.GetID() != 0 {
		return userObj, nil
	}
	if u.conf.Provision == nil {
		return zero, logincode.ErrInvalidCode
	}
	return u.conf.Provision(ctx, item.Email)
}

func (u *Usecase[T]) hash(id uuid.UUID, code string) []byte {
	mac := hmac.New(sha256.New, u.key)
	_, _ = mac.Write(id[:])
	_, _ = mac.Write([]byte(code))
	return mac.Sum(nil)
}

func newCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

func normalizeEmail(email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	// The parser also accepts "Name <address>"
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || len(email) > 254 {
		return "", logincode.ErrInvalidEmail
	}
	return email, nil
}
