package directives

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/99designs/gqlgen/graphql"
	"github.com/demdxx/gocast/v2"
	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/vektah/gqlparser/v2/ast"
	"go.uber.org/zap"
	"golang.org/x/sync/singleflight"

	"github.com/geniusrabbit/blaze-api/pkg/cache"
	"github.com/geniusrabbit/blaze-api/pkg/context/ctxlogger"
	"github.com/geniusrabbit/blaze-api/server/graphql/context/gqlapicache"
)

const (
	// DefaultCacheDataL1Size is the default number of values kept in process.
	DefaultCacheDataL1Size = 10_000
	// DefaultCacheDataL1MaxTTL is the default longest time a value stays in process.
	DefaultCacheDataL1MaxTTL = time.Hour
)

// CacheDataOptions configures the @cacheData directive.
type CacheDataOptions struct {
	// L1Size is how many values the in-process cache keeps (least recently
	// used ones are dropped first). 0 means DefaultCacheDataL1Size; a negative
	// value turns the in-process cache off.
	L1Size int

	// L1MaxTTL caps how long a value stays in process, whatever the ttl of
	// the field. 0 means DefaultCacheDataL1MaxTTL.
	L1MaxTTL time.Duration

	// L2 is a cache shared by the replicas, such as Redis. Values are stored
	// there as JSON with their Go type name. nil means the client put in the
	// request context with gqlapicache.WithGqlApiCache, if any.
	L2 cache.Client
}

// CacheDataDirective implements @cacheData.
//
// A value is looked up in the in-process cache (L1) first, which keeps the
// resolver result as it is, without any encoding; then in the shared cache
// (L2), if there is one; then the resolver runs. Concurrent requests for the
// same key wait for one resolver call.
//
// Cached values are shared between requests, so resolvers and the fields
// below them must not change the objects they return.
type CacheDataDirective struct {
	l1    *expirable.LRU[string, l1Entry]
	l2    cache.Client
	group singleflight.Group

	noClientOnce sync.Once
}

type l1Entry struct {
	value     any
	expiresAt time.Time
}

// NewCacheData returns a @cacheData directive with its own caches.
func NewCacheData(opts CacheDataOptions) *CacheDataDirective {
	d := &CacheDataDirective{l2: opts.L2}
	if opts.L1Size >= 0 {
		size := opts.L1Size
		if size == 0 {
			size = DefaultCacheDataL1Size
		}
		maxTTL := opts.L1MaxTTL
		if maxTTL <= 0 {
			maxTTL = DefaultCacheDataL1MaxTTL
		}
		d.l1 = expirable.NewLRU[string, l1Entry](size, nil, maxTTL)
	}
	return d
}

// defaultCacheData serves the CacheData function: no in-process cache, only
// the client from the request context, as before NewCacheData.
var defaultCacheData = NewCacheData(CacheDataOptions{L1Size: -1})

// CacheData is a GraphQL directive that caches the result of a field/method
// for a specified time to live (ttl) in seconds, in the cache client put in
// the request context with gqlapicache.WithGqlApiCache. Prefer
// NewCacheData(...).Directive, which also keeps values in process.
func CacheData(ctx context.Context, obj any, next graphql.Resolver, ttl int, keyTmp *string, fields []string) (any, error) {
	return defaultCacheData.Directive(ctx, obj, next, ttl, keyTmp, fields)
}

// Directive is the @cacheData resolver, for the generated DirectiveRoot.
//
// Values are isolated per session user, account and credential scopes,
// because resolvers filter data by them. The directive only works when
// declared in the schema (FIELD_DEFINITION) and in queries: it is ignored
// when a client puts it on a field, and in mutations and subscriptions.
func (d *CacheDataDirective) Directive(ctx context.Context, obj any, next graphql.Resolver, ttl int, keyTmp *string, fields []string) (any, error) {
	l2, flightPrefix := d.l2, ""
	if l2 == nil {
		if l2 = gqlapicache.GetGqlApiCache(ctx); l2 != nil {
			// Requests with different clients must not share a resolver call
			flightPrefix = fmt.Sprintf("%p:", l2)
		}
	}
	if d.l1 == nil && l2 == nil {
		d.noClientOnce.Do(func() {
			ctxlogger.Get(ctx).Warn("@cacheData has no cache: pass one to NewCacheData or the request context")
		})
		return next(ctx)
	}
	if ttl <= 0 {
		return next(ctx)
	}

	fc := graphql.GetFieldContext(ctx)
	if isQueryDirective(fc, "cacheData") {
		ctxlogger.Get(ctx).Debug("Ignoring @cacheData set in the query")
		return next(ctx)
	}
	opCtx := graphql.GetOperationContext(ctx)
	if opCtx != nil && opCtx.Operation != nil && opCtx.Operation.Operation != ast.Query {
		return next(ctx)
	}

	key := sessionCacheKeyPrefix(ctx) + fieldCacheKey(fc, opCtx, obj, gocast.PtrAsValue(keyTmp, ""), fields)
	lifetime := time.Duration(ttl) * time.Second
	log := ctxlogger.Get(ctx)

	if value, ok := d.getL1(key); ok {
		log.Debug("Cache hit", zap.String("key", key), zap.String("level", "L1"))
		return value, nil
	}

	value, err, _ := d.group.Do(flightPrefix+key, func() (any, error) {
		if l2 != nil {
			value, err := getL2(ctx, l2, key)
			if err == nil {
				log.Debug("Cache hit", zap.String("key", key), zap.String("level", "L2"))
				// The remaining lifetime isn't known: keep the value in process for the full ttl
				d.setL1(key, value, lifetime)
				return value, nil
			}
			if !errors.Is(err, cache.ErrEntryNotFound) && !errors.Is(err, errUnknownType) {
				log.Warn("Cache read failed", zap.String("key", key), zap.Error(err))
			}
		}

		value, err := next(ctx)
		if err != nil {
			return nil, err
		}
		d.setL1(key, value, lifetime)
		if l2 != nil {
			if err := setL2(ctx, l2, key, value, lifetime); err != nil {
				log.Warn("Cache write failed",
					zap.String("key", key),
					zap.Error(err),
					zap.Any("type", reflect.TypeOf(value)),
				)
			}
		}
		return value, nil
	})
	return value, err
}

func (d *CacheDataDirective) getL1(key string) (any, bool) {
	if d.l1 == nil {
		return nil, false
	}
	entry, ok := d.l1.Get(key)
	if !ok {
		return nil, false
	}
	if time.Now().After(entry.expiresAt) {
		d.l1.Remove(key)
		return nil, false
	}
	return entry.value, true
}

func (d *CacheDataDirective) setL1(key string, value any, lifetime time.Duration) {
	if d.l1 != nil {
		d.l1.Add(key, l1Entry{value: value, expiresAt: time.Now().Add(lifetime)})
	}
}

func getL2(ctx context.Context, cli cache.Client, key string) (any, error) {
	var env cacheEnvelope
	if err := cli.Get(ctx, key, &env); err != nil {
		return nil, err
	}
	return decodeCacheValue(&env)
}

func setL2(ctx context.Context, cli cache.Client, key string, value any, lifetime time.Duration) error {
	env, err := encodeCacheValue(value)
	if err != nil {
		return err
	}
	return cli.Set(ctx, key, env, lifetime)
}

// isQueryDirective reports whether the directive is set on the field in the
// query document (by the client), not in the schema.
func isQueryDirective(fc *graphql.FieldContext, name string) bool {
	return fc != nil && fc.Field.Field != nil && fc.Field.Directives.ForName(name) != nil
}
