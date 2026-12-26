package usecase

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/geniusrabbit/blaze-api/pkg/context/database"
	"github.com/geniusrabbit/blaze-api/pkg/context/session"
	"github.com/geniusrabbit/blaze-api/pkg/permissions"
	baserepo "github.com/geniusrabbit/blaze-api/repository"
	"github.com/geniusrabbit/blaze-api/repository/passkey"
	"github.com/geniusrabbit/blaze-api/repository/passkey/repository"
	"github.com/geniusrabbit/blaze-api/repository/user/testutil"
)

const (
	testRPID   = "example.com"
	testOrigin = "https://app.example.com"

	flagsPresent  = 0x01
	flagsVerified = 0x01 | 0x04
)

// device is a software authenticator with one passkey.
type device struct {
	key    *ecdsa.PrivateKey
	id     []byte
	handle []byte
	count  uint32

	origin string
	flags  byte
}

func newDevice(t *testing.T) *device {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return &device{key: key, id: id, origin: testOrigin, flags: flagsVerified}
}

type ceremonyOptions struct {
	PublicKey struct {
		Challenge string `json:"challenge"`
		RPID      string `json:"rpId"`
		User      struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"user"`
		ExcludeCredentials []any `json:"excludeCredentials"`
	} `json:"publicKey"`
}

func parseOptions(t *testing.T, ceremony *passkey.Ceremony) (res ceremonyOptions) {
	t.Helper()
	data, err := json.Marshal(ceremony.Options)
	if err == nil {
		err = json.Unmarshal(data, &res)
	}
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func b64(data []byte) string { return base64.RawURLEncoding.EncodeToString(data) }

func (d *device) clientData(kind, challenge string) []byte {
	data, _ := json.Marshal(map[string]any{"type": kind, "challenge": challenge, "origin": d.origin})
	return data
}

func (d *device) authData(flags byte) []byte {
	hash := sha256.Sum256([]byte(testRPID))
	return binary.BigEndian.AppendUint32(append(hash[:], flags), d.count)
}

func (d *device) create(t *testing.T, ceremony *passkey.Ceremony) []byte {
	t.Helper()
	options := parseOptions(t, ceremony)
	d.handle, _ = base64.RawURLEncoding.DecodeString(options.PublicKey.User.ID)

	point, err := d.key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	publicKey, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: point[1:33], -3: point[33:]})
	if err != nil {
		t.Fatal(err)
	}
	const attested = 0x40
	authData := append(d.authData(d.flags|attested), make([]byte, 16)...)
	authData = binary.BigEndian.AppendUint16(authData, uint16(len(d.id)))
	authData = append(append(authData, d.id...), publicKey...)
	object, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": authData})
	if err != nil {
		t.Fatal(err)
	}
	return d.response(map[string]any{
		"clientDataJSON":    b64(d.clientData("webauthn.create", options.PublicKey.Challenge)),
		"attestationObject": b64(object),
	})
}

func (d *device) get(t *testing.T, ceremony *passkey.Ceremony) []byte {
	t.Helper()
	clientData := d.clientData("webauthn.get", parseOptions(t, ceremony).PublicKey.Challenge)
	authData := d.authData(d.flags)
	clientHash := sha256.Sum256(clientData)
	digest := sha256.Sum256(append(append([]byte{}, authData...), clientHash[:]...))
	signature, err := ecdsa.SignASN1(rand.Reader, d.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return d.response(map[string]any{
		"clientDataJSON":    b64(clientData),
		"authenticatorData": b64(authData),
		"signature":         b64(signature),
		"userHandle":        b64(d.handle),
	})
}

func (d *device) response(response map[string]any) []byte {
	data, _ := json.Marshal(map[string]any{
		"id": b64(d.id), "rawId": b64(d.id), "type": "public-key",
		"response": response, "clientExtensionResults": map[string]any{},
	})
	return data
}

type users struct{}

func (users) Get(_ context.Context, id uint64) (*testutil.User, error) {
	if id > 100 {
		return nil, gorm.ErrRecordNotFound
	}
	u := testutil.Stub(id)
	u.SetEmail(fmt.Sprintf("user%d@example.com", id))
	return u, nil
}

type env struct {
	*Usecase[*testutil.User]
	db  *gorm.DB
	ctx context.Context // without a session
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())),
		&gorm.Config{Logger: logger.Discard, SkipDefaultTransaction: true})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&passkey.Passkey{}, &passkey.Challenge{}); err != nil {
		t.Fatal(err)
	}
	uc, err := New(Config[*testutil.User]{
		Passkeys: repository.New(), Users: users{},
		RPID: testRPID, RPName: "Test", Origins: []string{testOrigin},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &env{Usecase: uc, db: db, ctx: permissions.WithManager(database.WithDatabase(context.Background(), db, db), permissions.NewTestManager(context.Background()))}
}

func (e *env) as(userID uint64, authorizer string) context.Context {
	return session.WithAuthorizerCode(session.WithUserAccount(e.ctx, testutil.Stub(userID), nil), authorizer)
}

func (e *env) register(t *testing.T, userID uint64, d *device) *passkey.Passkey {
	t.Helper()
	ctx := e.as(userID, "jwt")
	ceremony, err := e.BeginRegistration(ctx)
	if err != nil {
		t.Fatal(err)
	}
	item, err := e.FinishRegistration(ctx, ceremony.ChallengeID, d.create(t, ceremony), "phone")
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func (e *env) begin(t *testing.T) *passkey.Ceremony {
	t.Helper()
	ceremony, err := e.BeginLogin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return ceremony
}

func (e *env) mustReject(t *testing.T, ceremony *passkey.Ceremony, response []byte) {
	t.Helper()
	if u, err := e.FinishLogin(e.ctx, ceremony.ChallengeID, response); !errors.Is(err, passkey.ErrInvalidPasskey) || u != nil {
		t.Fatalf("user = %v, err = %v; want ErrInvalidPasskey", u, err)
	}
}

func TestPasskeyLogin(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	phone, laptop, other := newDevice(t), newDevice(t), newDevice(t)
	first := e.register(t, 5, phone)
	e.register(t, 5, laptop)
	e.register(t, 6, other)
	if first.Name != "phone" || first.UserID != 5 {
		t.Fatalf("passkey = %+v", first)
	}
	if string(phone.handle) != string(laptop.handle) || string(phone.handle) == string(other.handle) || len(phone.handle) != 64 {
		t.Fatal("the user handle must be the same for the user and differ between users")
	}

	for d, want := range map[*device]uint64{phone: 5, laptop: 5, other: 6} {
		ceremony := e.begin(t)
		response := d.get(t, ceremony)
		u, err := e.FinishLogin(e.ctx, ceremony.ChallengeID, response)
		if err != nil || u.GetID() != want {
			t.Fatalf("user = %v, err = %v; want %d", u, err, want)
		}
		// The same answer again
		e.mustReject(t, ceremony, response)
	}
	list, err := e.List(e.as(5, "jwt"))
	if err != nil || len(list) != 2 || list[0].LastUsedAt == nil {
		t.Fatalf("list = %+v, err = %v", list, err)
	}
}

func TestPasskeyLoginRejected(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	d := newDevice(t)
	e.register(t, 5, d)

	cases := map[string]func(d *device){
		"another site":          func(d *device) { d.origin = "https://evil.example.org" },
		"no user verification":  func(d *device) { d.flags = flagsPresent },
		"another key":           func(d *device) { d.key = newDevice(t).key },
		"unknown credential":    func(d *device) { d.id = []byte("unknown") },
		"handle of other user":  func(d *device) { d.handle = []byte("other") },
		"answer without handle": func(d *device) { d.handle = nil },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			bad := *d
			change(&bad)
			ceremony := e.begin(t)
			e.mustReject(t, ceremony, bad.get(t, ceremony))
		})
	}

	t.Run("answer to another challenge", func(t *testing.T) {
		response := d.get(t, e.begin(t))
		e.mustReject(t, e.begin(t), response)
	})
	t.Run("expired", func(t *testing.T) {
		ceremony := e.begin(t)
		if err := e.db.Model(&passkey.Challenge{}).Where("id = ?", ceremony.ChallengeID).
			Update("expires_at", time.Now().Add(-time.Second)).Error; err != nil {
			t.Fatal(err)
		}
		e.mustReject(t, ceremony, d.get(t, ceremony))
	})
	t.Run("cloned", func(t *testing.T) {
		clone := *d
		d.count = 10
		ceremony := e.begin(t)
		if _, err := e.FinishLogin(e.ctx, ceremony.ChallengeID, d.get(t, ceremony)); err != nil {
			t.Fatal(err)
		}
		clone.count = 3
		ceremony = e.begin(t)
		e.mustReject(t, ceremony, clone.get(t, ceremony))
	})
	t.Run("deleted user", func(t *testing.T) {
		if err := e.db.Model(&passkey.Passkey{}).Where("user_id = ?", 5).Update("user_id", 500).Error; err != nil {
			t.Fatal(err)
		}
		d.count = 20
		ceremony := e.begin(t)
		e.mustReject(t, ceremony, d.get(t, ceremony))
	})
}

func TestPasskeyManagement(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	for _, ctx := range []context.Context{e.ctx, e.as(5, "oauth2"), e.as(5, session.AuthorizerCodeDirectToken)} {
		if _, err := e.BeginRegistration(ctx); !errors.Is(err, passkey.ErrSessionNotAllowed) {
			t.Errorf("err = %v, want ErrSessionNotAllowed", err)
		}
	}

	// A registration can't be finished by another user
	d := newDevice(t)
	ceremony, err := e.BeginRegistration(e.as(5, "jwt"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.FinishRegistration(e.as(6, "jwt"), ceremony.ChallengeID, d.create(t, ceremony), ""); !errors.Is(err, passkey.ErrInvalidPasskey) {
		t.Fatalf("err = %v, want ErrInvalidPasskey", err)
	}

	item := e.register(t, 5, d)
	if ceremony, err = e.BeginRegistration(e.as(5, "jwt")); err != nil {
		t.Fatal(err)
	}
	if options := parseOptions(t, ceremony); len(options.PublicKey.ExcludeCredentials) != 1 || options.PublicKey.User.Name != "user5@example.com" {
		t.Errorf("options = %+v", options)
	}

	if err := e.Delete(e.as(6, "jwt"), item.ID); !errors.Is(err, baserepo.ErrNotFound) {
		t.Fatalf("err = %v: a passkey of another user", err)
	}
	if err := e.Delete(e.as(5, "jwt"), item.ID); err != nil {
		t.Fatal(err)
	}
	login := e.begin(t)
	e.mustReject(t, login, d.get(t, login))
}
