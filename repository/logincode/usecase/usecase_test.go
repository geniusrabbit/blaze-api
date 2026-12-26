package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/geniusrabbit/blaze-api/pkg/context/database"
	"github.com/geniusrabbit/blaze-api/pkg/messanger"
	"github.com/geniusrabbit/blaze-api/repository/logincode"
	"github.com/geniusrabbit/blaze-api/repository/logincode/repository"
	"github.com/geniusrabbit/blaze-api/repository/user/testutil"
)

const knownEmail = "known@example.com"

type users map[string]*testutil.User

func (u users) GetByEmail(_ context.Context, email string) (*testutil.User, error) {
	return u[email], nil
}

type env struct {
	*Usecase[*testutil.User]
	ctx  context.Context
	db   *gorm.DB
	sent chan string
}

func newEnv(t *testing.T, provision func(context.Context, string) (*testutil.User, error)) *env {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())),
		&gorm.Config{Logger: logger.Discard, SkipDefaultTransaction: true})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&logincode.LoginCode{}); err != nil {
		t.Fatal(err)
	}
	uc, err := New(Config[*testutil.User]{
		Codes:     repository.New(),
		Users:     users{knownEmail: testutil.Stub(7)},
		Provision: provision,
		Secret:    []byte(strings.Repeat("s", 32)),
	})
	if err != nil {
		t.Fatal(err)
	}
	e := &env{Usecase: uc, db: db, sent: make(chan string, 100)}
	e.ctx = messanger.WithMessanger(database.WithDatabase(context.Background(), db, db),
		messanger.MessangerFunc(func(_ context.Context, name string, to []string, vars map[string]any) error {
			if name != MessageName || len(to) != 1 {
				t.Errorf("message %q to %v", name, to)
			}
			e.sent <- vars["code"].(string)
			return nil
		}))
	return e
}

func (e *env) request(t *testing.T, email string) (uuid.UUID, string) {
	t.Helper()
	item, err := e.Request(e.ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-e.sent:
		return item.ID, code
	case <-time.After(5 * time.Second):
		t.Fatal("the code is not sent")
		return uuid.Nil, ""
	}
}

func wrongCode(code string) string {
	if code[0] == '0' {
		return "1" + code[1:]
	}
	return "0" + code[1:]
}

func (e *env) mustReject(t *testing.T, id uuid.UUID, code string) {
	t.Helper()
	if u, err := e.Verify(e.ctx, id, code); !errors.Is(err, logincode.ErrInvalidCode) || u != nil {
		t.Fatalf("user = %v, err = %v; want ErrInvalidCode", u, err)
	}
}

func TestLoginCodeWorksOnce(t *testing.T) {
	t.Parallel()

	e := newEnv(t, nil)
	id, code := e.request(t, " Known@Example.com ")
	if len(code) != 6 {
		t.Fatalf("code = %q", code)
	}
	e.mustReject(t, id, wrongCode(code))
	e.mustReject(t, uuid.New(), code)

	// Parallel requests with the right code: only one gets in
	var (
		wg sync.WaitGroup
		ok atomic.Int32
	)
	for range 4 {
		wg.Go(func() {
			if u, err := e.Verify(e.ctx, id, code); err == nil && u.GetID() == 7 {
				ok.Add(1)
			}
		})
	}
	wg.Wait()
	if ok.Load() != 1 {
		t.Fatalf("%d logins with one code", ok.Load())
	}
}

func TestLoginCodeAttempts(t *testing.T) {
	t.Parallel()

	e := newEnv(t, nil)
	id, code := e.request(t, knownEmail)
	for range defaultMaxAttempts {
		e.mustReject(t, id, wrongCode(code))
	}
	e.mustReject(t, id, code)

	// A new code still works
	id, code = e.request(t, knownEmail)
	if _, err := e.Verify(e.ctx, id, code); err != nil {
		t.Fatal(err)
	}
}

func TestLoginCodeAttemptsOfAllCodes(t *testing.T) {
	t.Parallel()

	e := newEnv(t, nil)
	id, code := e.request(t, knownEmail)
	// Requests that slipped through the limit together
	spent := &logincode.LoginCode{
		ID: uuid.New(), Email: knownEmail, CodeHash: []byte{1}, Attempts: defaultMaxAttempts * defaultMaxPerHour,
		CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Minute),
	}
	if err := e.db.Create(spent).Error; err != nil {
		t.Fatal(err)
	}
	e.mustReject(t, id, code)
}

func TestLoginCodeExpires(t *testing.T) {
	t.Parallel()

	e := newEnv(t, nil)
	id, code := e.request(t, knownEmail)
	if err := e.db.Model(&logincode.LoginCode{}).Where("id = ?", id).
		Update("expires_at", time.Now().Add(-time.Second)).Error; err != nil {
		t.Fatal(err)
	}
	e.mustReject(t, id, code)
}

func TestLoginCodeUnknownEmail(t *testing.T) {
	t.Parallel()

	e := newEnv(t, nil)
	item, err := e.Request(e.ctx, "nobody@example.com")
	if err != nil || item == nil {
		t.Fatalf("err = %v: the answer tells that the email is unknown", err)
	}
	select {
	case <-e.sent:
		t.Fatal("a code was sent to an unknown email")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestLoginCodeProvision(t *testing.T) {
	t.Parallel()

	var created []string
	e := newEnv(t, func(_ context.Context, email string) (*testutil.User, error) {
		created = append(created, email)
		return testutil.Stub(8), nil
	})
	id, code := e.request(t, "New@example.com")
	if len(created) != 0 {
		t.Fatal("the user is created before the email is confirmed")
	}
	u, err := e.Verify(e.ctx, id, code)
	if err != nil || u.GetID() != 8 || len(created) != 1 || created[0] != "new@example.com" {
		t.Fatalf("user = %v, err = %v, created = %v", u, err, created)
	}
}

func TestLoginCodeRequestLimit(t *testing.T) {
	t.Parallel()

	e := newEnv(t, nil)
	for _, email := range []string{knownEmail, "nobody@example.com"} {
		for range defaultMaxPerHour {
			if _, err := e.Request(e.ctx, email); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := e.Request(e.ctx, email); !errors.Is(err, logincode.ErrTooManyRequests) {
			t.Fatalf("%s: err = %v, want ErrTooManyRequests", email, err)
		}
	}
}

func TestLoginCodeInvalidInput(t *testing.T) {
	t.Parallel()

	e := newEnv(t, nil)
	for _, email := range []string{"", "nobody", "Name <known@example.com>", "a@b.c\r\nBcc: x@y.z"} {
		if _, err := e.Request(e.ctx, email); !errors.Is(err, logincode.ErrInvalidEmail) {
			t.Errorf("%q: err = %v, want ErrInvalidEmail", email, err)
		}
	}
	// The dummy messanger would write the code to the log
	if _, err := e.Request(messanger.WithMessanger(e.ctx, &messanger.DummyMessanger{}), knownEmail); err == nil {
		t.Error("a code is created without a messanger")
	}
	if _, err := New(Config[*testutil.User]{Codes: repository.New(), Users: users{}, Secret: []byte("short")}); err == nil {
		t.Error("a short secret is accepted")
	}
}
