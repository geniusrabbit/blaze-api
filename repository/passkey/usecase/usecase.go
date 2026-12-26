// Package usecase implements the registration of passkeys and the login.
package usecase

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/demdxx/gocast/v2"
	"github.com/geniusrabbit/gosql/v2"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/geniusrabbit/blaze-api/pkg/auth/jwt"
	"github.com/geniusrabbit/blaze-api/pkg/context/ctxlogger"
	"github.com/geniusrabbit/blaze-api/pkg/context/session"
	"github.com/geniusrabbit/blaze-api/pkg/messanger"
	"github.com/geniusrabbit/blaze-api/repository/passkey"
	"github.com/geniusrabbit/blaze-api/repository/user"
)

// MessageName is the messanger template that tells the user about a new
// passkey. Variables: email, name.
const MessageName = "user.passkey-added"

const (
	challengeTTL     = 5 * time.Minute
	maxPasskeys      = 20
	userHandleLength = 64
	maxNameLength    = 100
	defaultName      = "Passkey"
)

var errConfig = errors.New("passkey: the passkey and user repositories are required")

// UserGetter loads the user of a passkey, see user.Repository.
type UserGetter[T user.Model] interface {
	Get(ctx context.Context, id uint64) (T, error)
}

// Config of passkeys.
type Config[T user.Model] struct {
	Passkeys passkey.Repository
	Users    UserGetter[T]

	// RPID is the domain of the service, e.g. "example.com". Passkeys are
	// bound to it: after a change all of them stop working.
	RPID string
	// RPName is shown to the user.
	RPName string
	// Origins of the web front-ends, e.g. "https://app.example.com".
	Origins []string
	// AppOrigins of Android applications: "android:apk-key-hash:...". iOS
	// applications use the https origin of the RPID.
	AppOrigins []string

	// UserName is shown in the account picker. The email by default.
	UserName func(T) string
	// ManageAuthorizers lists the codes of authorizers whose sessions can
	// manage passkeys, only the JWT login sessions by default.
	ManageAuthorizers []string
}

// Usecase of passkeys.
type Usecase[T user.Model] struct {
	conf Config[T]
	web  *webauthn.WebAuthn
}

// New passkey usecase.
func New[T user.Model](conf Config[T]) (*Usecase[T], error) {
	if conf.Passkeys == nil || conf.Users == nil {
		return nil, errConfig
	}
	if conf.UserName == nil {
		conf.UserName = defaultUserName[T]
	}
	if len(conf.ManageAuthorizers) == 0 {
		conf.ManageAuthorizers = []string{jwt.AuthorizerCode}
	}
	timeout := webauthn.TimeoutConfig{Enforce: true, Timeout: challengeTTL, TimeoutUVD: challengeTTL}
	web, err := webauthn.New(&webauthn.Config{
		RPID:            conf.RPID,
		RPDisplayName:   conf.RPName,
		RPOrigins:       conf.Origins,
		RPOpaqueOrigins: conf.AppOrigins,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			// Discoverable: the login doesn't ask for an email first
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			RequireResidentKey: protocol.ResidentKeyRequired(),
			// The passkey is the only factor, so a biometric check or a PIN is a must
			UserVerification: protocol.VerificationRequired,
		},
		Timeouts: webauthn.TimeoutsConfig{Login: timeout, Registration: timeout},
	})
	if err != nil {
		return nil, err
	}
	return &Usecase[T]{conf: conf, web: web}, nil
}

// BeginRegistration of a passkey for the user of the session.
func (u *Usecase[T]) BeginRegistration(ctx context.Context) (*passkey.Ceremony, error) {
	userID, err := u.sessionUserID(ctx)
	if err != nil {
		return nil, err
	}
	webUser, err := u.webUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if len(webUser.credentials) >= maxPasskeys {
		return nil, passkey.ErrTooManyPasskeys
	}
	exclude := make([]protocol.CredentialDescriptor, 0, len(webUser.credentials))
	for _, credential := range webUser.credentials {
		exclude = append(exclude, credential.Descriptor())
	}
	options, data, err := u.web.BeginRegistration(webUser, webauthn.WithExclusions(exclude))
	if err != nil {
		return nil, err
	}
	return u.begin(ctx, passkey.KindRegistration, userID, options, data)
}

// FinishRegistration checks the answer of the authenticator and stores the passkey.
func (u *Usecase[T]) FinishRegistration(ctx context.Context, challengeID uuid.UUID, response []byte, name string) (*passkey.Passkey, error) {
	userID, err := u.sessionUserID(ctx)
	if err != nil {
		return nil, err
	}
	data, err := u.take(ctx, challengeID, passkey.KindRegistration, userID)
	if err != nil {
		return nil, err
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(response)
	if err != nil {
		return nil, invalid(ctx, "parse the registration", err)
	}
	webUser, err := u.webUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	// The first passkey of the user: the handle was generated for this ceremony
	webUser.handle = data.UserID
	credential, err := u.web.CreateCredential(webUser, *data, parsed)
	if err != nil {
		return nil, invalid(ctx, "check the registration", err)
	}

	item := &passkey.Passkey{
		UserID:       userID,
		Name:         cleanName(name),
		UserHandle:   data.UserID,
		CredentialID: credential.ID,
		Credential:   gosql.JSON[webauthn.Credential]{Data: *credential},
		CreatedAt:    time.Now(),
	}
	if err := u.conf.Passkeys.Create(ctx, item); err != nil {
		return nil, err
	}
	u.notify(ctx, webUser.user, item)
	return item, nil
}

// List the passkeys of the session user.
func (u *Usecase[T]) List(ctx context.Context) ([]*passkey.Passkey, error) {
	userID, err := u.sessionUserID(ctx)
	if err != nil {
		return nil, err
	}
	return u.conf.Passkeys.ListByUser(ctx, userID)
}

// Delete a passkey of the session user.
func (u *Usecase[T]) Delete(ctx context.Context, id uint64) error {
	userID, err := u.sessionUserID(ctx)
	if err != nil {
		return err
	}
	return u.conf.Passkeys.Delete(ctx, userID, id)
}

// BeginLogin starts a login. The user is not known yet: the authenticator
// offers the passkeys it has for the service.
func (u *Usecase[T]) BeginLogin(ctx context.Context) (*passkey.Ceremony, error) {
	options, data, err := u.web.BeginDiscoverableLogin()
	if err != nil {
		return nil, err
	}
	return u.begin(ctx, passkey.KindLogin, 0, options, data)
}

// FinishLogin checks the answer of the authenticator and returns its user.
func (u *Usecase[T]) FinishLogin(ctx context.Context, challengeID uuid.UUID, response []byte) (T, error) {
	var zero T
	data, err := u.take(ctx, challengeID, passkey.KindLogin, 0)
	if err != nil {
		return zero, err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(response)
	if err != nil {
		return zero, invalid(ctx, "parse the login", err)
	}
	item, err := u.conf.Passkeys.GetByCredentialID(ctx, parsed.RawID)
	if err != nil {
		return zero, err
	}
	if item == nil {
		return zero, invalid(ctx, "find the passkey", nil)
	}
	// The library compares the handle from the answer with the stored one
	handler := func(_, _ []byte) (webauthn.User, error) {
		return &webUser[T]{handle: item.UserHandle, credentials: []webauthn.Credential{item.Credential.Data}}, nil
	}
	_, credential, err := u.web.ValidatePasskeyLogin(handler, *data, parsed)
	if err != nil {
		return zero, invalid(ctx, "check the login", err)
	}
	if credential.Authenticator.CloneWarning {
		return zero, invalid(ctx, "check the signature counter: the passkey may be cloned", nil)
	}

	userObj, err := u.conf.Users.Get(ctx, item.UserID)
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && gocast.IsNil(userObj)) {
		return zero, invalid(ctx, "find the user of the passkey", nil)
	}
	if err != nil {
		return zero, err
	}
	now := time.Now()
	item.Credential.Data, item.LastUsedAt = *credential, &now
	if err := u.conf.Passkeys.UpdateUsage(ctx, item); err != nil {
		return zero, err
	}
	return userObj, nil
}

func (u *Usecase[T]) begin(ctx context.Context, kind string, userID uint64, options any, data *webauthn.SessionData) (*passkey.Ceremony, error) {
	now := time.Now()
	challenge := &passkey.Challenge{
		ID:        uuid.New(),
		Kind:      kind,
		UserID:    userID,
		Data:      gosql.JSON[webauthn.SessionData]{Data: *data},
		CreatedAt: now,
		ExpiresAt: now.Add(challengeTTL),
	}
	if err := u.conf.Passkeys.CreateChallenge(ctx, challenge); err != nil {
		return nil, err
	}
	return &passkey.Ceremony{ChallengeID: challenge.ID, Options: options}, nil
}

func (u *Usecase[T]) take(ctx context.Context, id uuid.UUID, kind string, userID uint64) (*webauthn.SessionData, error) {
	challenge, err := u.conf.Passkeys.TakeChallenge(ctx, id, kind, userID, time.Now())
	if err != nil {
		return nil, err
	}
	if challenge == nil {
		return nil, invalid(ctx, "find the challenge", nil)
	}
	return &challenge.Data.Data, nil
}

func (u *Usecase[T]) sessionUserID(ctx context.Context) (uint64, error) {
	if !slices.Contains(u.conf.ManageAuthorizers, session.AuthorizerCode(ctx)) {
		return 0, passkey.ErrSessionNotAllowed
	}
	userObj, _ := session.UserAccount(ctx)
	if gocast.IsNil(userObj) || userObj.IsAnonymous() || userObj.GetID() == 0 {
		return 0, passkey.ErrSessionNotAllowed
	}
	return userObj.GetID(), nil
}

// webUser loads the user with the passkeys.
func (u *Usecase[T]) webUser(ctx context.Context, userID uint64) (*webUser[T], error) {
	userObj, err := u.conf.Users.Get(ctx, userID)
	if err != nil {
		return nil, err
	}
	list, err := u.conf.Passkeys.ListByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	res := &webUser[T]{user: userObj, name: u.conf.UserName(userObj)}
	for _, item := range list {
		res.handle = item.UserHandle
		res.credentials = append(res.credentials, item.Credential.Data)
	}
	if len(res.handle) == 0 {
		res.handle = make([]byte, userHandleLength)
		if _, err := rand.Read(res.handle); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// notify tells the user about the new passkey: it may be not them who added it.
func (u *Usecase[T]) notify(ctx context.Context, userObj T, item *passkey.Passkey) {
	sender := messanger.Get(ctx)
	withEmail, ok := any(userObj).(user.EmailModel)
	if !ok || withEmail.GetEmail() == "" || !sender.IsEnabled() {
		return
	}
	err := sender.Send(ctx, MessageName, []string{withEmail.GetEmail()}, map[string]any{
		"email": withEmail.GetEmail(),
		"name":  item.Name,
	})
	if err != nil {
		ctxlogger.Get(ctx).Error("Error sending passkey notification",
			zap.String("msgname", MessageName), zap.Error(err))
	}
}

// webUser implements webauthn.User.
type webUser[T user.Model] struct {
	user        T
	name        string
	handle      []byte
	credentials []webauthn.Credential
}

func (w *webUser[T]) WebAuthnID() []byte                         { return bytes.Clone(w.handle) }
func (w *webUser[T]) WebAuthnName() string                       { return w.name }
func (w *webUser[T]) WebAuthnDisplayName() string                { return w.name }
func (w *webUser[T]) WebAuthnCredentials() []webauthn.Credential { return w.credentials }

func defaultUserName[T user.Model](userObj T) string {
	if withEmail, ok := any(userObj).(user.EmailModel); ok && withEmail.GetEmail() != "" {
		return withEmail.GetEmail()
	}
	return "user " + strconv.FormatUint(userObj.GetID(), 10)
}

func cleanName(name string) string {
	name = strings.TrimSpace(strings.ToValidUTF8(name, ""))
	if runes := []rune(name); len(runes) > maxNameLength {
		name = string(runes[:maxNameLength])
	}
	return gocast.Or(name, defaultName)
}

// invalid logs the reason and returns the same error for all of them.
func invalid(ctx context.Context, step string, err error) error {
	fields := []zap.Field{zap.String("step", step), zap.Error(err)}
	var protoErr *protocol.Error
	if errors.As(err, &protoErr) {
		fields = append(fields, zap.String("details", protoErr.Details), zap.String("info", protoErr.DevInfo))
	}
	ctxlogger.Get(ctx).Info("Passkey rejected", fields...)
	return passkey.ErrInvalidPasskey
}
