package directives

import (
	"context"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/99designs/gqlgen/graphql"
	miniredis "github.com/alicebob/miniredis/v2"
	goredis "github.com/redis/go-redis/v9"
	"github.com/vektah/gqlparser/v2/ast"

	"github.com/geniusrabbit/blaze-api/pkg/cache/redis"
	"github.com/geniusrabbit/blaze-api/pkg/context/session"
	"github.com/geniusrabbit/blaze-api/pkg/permissions"
	"github.com/geniusrabbit/blaze-api/repository/user/testutil"
)

// cachedEvent is a model with no codec and no registration, like the
// generated models: gob couldn't cache a slice of it.
type cachedEvent struct {
	ID        uint64            `json:"id"`
	Name      string            `json:"name"`
	CreatedAt time.Time         `json:"created_at"`
	Price     *float64          `json:"price,omitempty"`
	Tags      map[string]string `json:"tags,omitempty"`
}

type cachedParent struct {
	ID uint64
}

type fieldCall struct {
	object    string
	field     string
	args      map[string]any
	obj       any
	operation ast.Operation
	userID    uint64
	scopes    []string
}

func (c fieldCall) ctx(t *testing.T) context.Context {
	t.Helper()
	ctx := context.Background()
	ctx = permissions.WithManager(ctx, permissions.NewTestManager(ctx))
	acc := &cacheTestAccount{}
	acc.ID = 10
	userID := c.userID
	if userID == 0 {
		userID = 1
	}
	ctx = session.WithUserAccount(ctx, testutil.Stub(userID), acc)
	if c.scopes != nil {
		ctx = session.WithCredentialScopeHolder(ctx)
		session.SetCredentialScopes(ctx, c.scopes)
	}
	operation := c.operation
	if operation == "" {
		operation = ast.Query
	}
	ctx = graphql.WithOperationContext(ctx, &graphql.OperationContext{
		OperationName: "Q",
		Operation:     &ast.OperationDefinition{Operation: operation},
	})
	object := c.object
	if object == "" {
		object = "Query"
	}
	return graphql.WithFieldContext(ctx, &graphql.FieldContext{
		Object: object,
		Field:  graphql.CollectedField{Field: &ast.Field{Name: c.field, Alias: c.field}},
		Args:   c.args,
	})
}

// run calls the directive and reports the result and whether the resolver ran.
func (c fieldCall) run(t *testing.T, d *CacheDataDirective, value any) (any, bool) {
	t.Helper()
	called := false
	res, err := d.Directive(c.ctx(t), c.obj, func(context.Context) (any, error) {
		called = true
		return value, nil
	}, 60, nil, nil)
	if err != nil {
		t.Fatalf("Directive: %v", err)
	}
	return res, called
}

func newMiniRedisCache(t *testing.T) *redis.Cache {
	t.Helper()
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mr.Close)
	return redis.New(goredis.NewClient(&goredis.Options{Addr: mr.Addr()}), 0)
}

func TestCacheDataL1KeepsValuesAsTheyAre(t *testing.T) {
	t.Parallel()

	d := NewCacheData(CacheDataOptions{})
	events := []*cachedEvent{{ID: 1, Name: "click"}}
	call := fieldCall{field: "events"}

	if _, called := call.run(t, d, events); !called {
		t.Fatal("first call wasn't resolved")
	}
	res, called := call.run(t, d, []*cachedEvent{})
	got, ok := res.([]*cachedEvent)
	if called || !ok || len(got) != 1 || got[0] != events[0] {
		t.Fatalf("res = %#v, called = %v; want the same objects from L1", res, called)
	}
}

func TestCacheDataL2RoundTripsUnregisteredTypes(t *testing.T) {
	t.Parallel()

	l2 := newMiniRedisCache(t)
	price := 2.5
	created := time.Date(2026, 12, 11, 8, 0, 0, 123, time.UTC)
	events := []*cachedEvent{{ID: 7, Name: "lead", CreatedAt: created, Price: &price, Tags: map[string]string{"a": "b"}}}
	call := fieldCall{field: "chain", args: map[string]any{"impressionID": "imp-1"}}

	if _, called := call.run(t, NewCacheData(CacheDataOptions{L1Size: -1, L2: l2}), events); !called {
		t.Fatal("first call wasn't resolved")
	}

	// Another replica: its own directive, nothing in its L1
	replica := NewCacheData(CacheDataOptions{L2: l2})
	res, called := call.run(t, replica, nil)
	got, ok := res.([]*cachedEvent)
	if called || !ok || len(got) != 1 {
		t.Fatalf("res = %#v (%T), called = %v; want the events from L2", res, res, called)
	}
	if e := got[0]; e.ID != 7 || e.Name != "lead" || !e.CreatedAt.Equal(created) || e.Price == nil || *e.Price != 2.5 || e.Tags["a"] != "b" {
		t.Fatalf("decoded event = %#v", e)
	}

	// The L2 hit is now in the replica's L1
	if res2, called := call.run(t, replica, nil); called || res2.([]*cachedEvent)[0] != got[0] {
		t.Fatal("the L2 hit wasn't kept in L1")
	}
}

func TestCacheDataL2UnknownTypeIsAMiss(t *testing.T) {
	t.Parallel()

	_, err := decodeCacheValue(&cacheEnvelope{Type: "example.com/none.Type", Data: []byte(`{}`)})
	if err != errUnknownType {
		t.Fatalf("err = %v, want errUnknownType", err)
	}
}

func TestCacheDataRegisterCacheType(t *testing.T) {
	t.Parallel()

	type registeredOnly struct{ N int }
	RegisterCacheType[[]registeredOnly]()
	res, err := decodeCacheValue(&cacheEnvelope{Type: cacheTypeName(reflect.TypeFor[[]registeredOnly]()), Data: []byte(`[{"N":3}]`)})
	if got, ok := res.([]registeredOnly); err != nil || !ok || len(got) != 1 || got[0].N != 3 {
		t.Fatalf("res = %#v, err = %v", res, err)
	}
}

func TestCacheDataKeyHoldsAllArgsAndParent(t *testing.T) {
	t.Parallel()

	d := NewCacheData(CacheDataOptions{})
	cases := []fieldCall{
		{field: "list", args: map[string]any{"filter": map[string]any{"status": "active"}, "page": 1}},
		{field: "list", args: map[string]any{"filter": map[string]any{"status": "paused"}, "page": 1}},
		{field: "list", args: map[string]any{"filter": map[string]any{"status": "active"}, "page": 2}},
		{object: "Campaign", field: "stats", obj: &cachedParent{ID: 1}},
		{object: "Campaign", field: "stats", obj: &cachedParent{ID: 2}},
		{field: "list", args: map[string]any{"filter": map[string]any{"status": "active"}, "page": 1}, scopes: []string{"read"}},
	}
	for i, c := range cases {
		if _, called := c.run(t, d, i); !called {
			t.Fatalf("case %d was served from another case's entry", i)
		}
	}
	for i, c := range cases {
		if res, called := c.run(t, d, -1); called || res != i {
			t.Fatalf("case %d: res = %v, called = %v; want its own entry", i, res, called)
		}
	}
}

func TestCacheDataKeyFollowsPointers(t *testing.T) {
	t.Parallel()

	type filter struct{ Status *string }
	a, b := "active", "active"
	if ka, kb := cacheKeyValue(filter{&a}), cacheKeyValue(filter{&b}); ka != kb {
		t.Fatalf("equal filters give keys %q and %q", ka, kb)
	}
}

func TestCacheDataSkipsMutations(t *testing.T) {
	t.Parallel()

	d := NewCacheData(CacheDataOptions{})
	call := fieldCall{field: "update", operation: ast.Mutation}
	for range 2 {
		if _, called := call.run(t, d, "x"); !called {
			t.Fatal("a mutation result was served from the cache")
		}
	}
}

func TestCacheDataL1EntryTTL(t *testing.T) {
	t.Parallel()

	d := NewCacheData(CacheDataOptions{})
	d.setL1("short", "v", -time.Second)
	if _, ok := d.getL1("short"); ok {
		t.Fatal("an expired entry was returned")
	}
	d.setL1("long", "v", time.Minute)
	if _, ok := d.getL1("long"); !ok {
		t.Fatal("a live entry wasn't returned")
	}
}

func TestCacheDataSingleflight(t *testing.T) {
	t.Parallel()

	d := NewCacheData(CacheDataOptions{})
	call := fieldCall{field: "slow"}
	var (
		calls   atomic.Int32
		release = make(chan struct{})
		wg      sync.WaitGroup
	)
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := d.Directive(call.ctx(t), nil, func(context.Context) (any, error) {
				calls.Add(1)
				<-release
				return "v", nil
			}, 60, nil, nil)
			if err != nil || res != "v" {
				t.Errorf("res = %v, err = %v", res, err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Fatalf("resolver ran %d times, want 1", n)
	}
}
