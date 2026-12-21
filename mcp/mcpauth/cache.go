package mcpauth

import (
	"sync"
	"time"

	"github.com/geniusrabbit/blaze-api/mcp/upstream"
)

// CacheOptions bound the verification cache.
type CacheOptions struct {
	// ValidLifetime: how long a verified token is trusted without asking
	// the API again. Default 60s. Revocation is not delayed for data: the
	// token itself goes to the API on every tool call.
	ValidLifetime time.Duration
	// InvalidLifetime: how long a rejected token is remembered. Default 10s.
	InvalidLifetime time.Duration
	// MaxEntries per map (valid and invalid separately, so a flood of random
	// tokens can't push out valid ones). Default 10000.
	MaxEntries int
	// Clock for tests; default time.Now.
	Clock func() time.Time
}

// Cache remembers verification results in memory, keyed by the SHA-256 of
// the token. It is per process: replicas verify independently.
type Cache struct {
	mutex   sync.Mutex
	options CacheOptions
	valid   map[string]validEntry
	invalid map[string]time.Time
}

type validEntry struct {
	principal Principal
	expires   time.Time
}

// NewCache returns a cache with options; zero fields take the defaults.
func NewCache(options CacheOptions) *Cache {
	if options.ValidLifetime <= 0 {
		options.ValidLifetime = time.Minute
	}
	if options.InvalidLifetime <= 0 {
		options.InvalidLifetime = 10 * time.Second
	}
	if options.MaxEntries <= 0 {
		options.MaxEntries = 10000
	}
	if options.Clock == nil {
		options.Clock = time.Now
	}
	return &Cache{
		options: options,
		valid:   map[string]validEntry{},
		invalid: map[string]time.Time{},
	}
}

type cacheState int

const (
	cacheMiss cacheState = iota
	cacheValid
	cacheInvalid
)

func (cache *Cache) lookup(fingerprint string) (Principal, cacheState) {
	if cache == nil {
		return Principal{}, cacheMiss
	}
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	now := cache.options.Clock()
	if entry, ok := cache.valid[fingerprint]; ok {
		if now.Before(entry.expires) {
			return entry.principal, cacheValid
		}
		delete(cache.valid, fingerprint)
	}
	if expires, ok := cache.invalid[fingerprint]; ok {
		if now.Before(expires) {
			return Principal{}, cacheInvalid
		}
		delete(cache.invalid, fingerprint)
	}
	return Principal{}, cacheMiss
}

func (cache *Cache) storeValid(fingerprint string, principal Principal) {
	if cache == nil {
		return
	}
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	now := cache.options.Clock()
	expires := now.Add(cache.options.ValidLifetime)
	if !principal.ExpiresAt.IsZero() && principal.ExpiresAt.Before(expires) {
		expires = principal.ExpiresAt
	}
	makeRoom(cache.valid, now, cache.options.MaxEntries, func(entry validEntry) time.Time { return entry.expires })
	cache.valid[fingerprint] = validEntry{principal: principal, expires: expires}
	delete(cache.invalid, fingerprint)
}

func (cache *Cache) storeInvalid(fingerprint string) {
	if cache == nil {
		return
	}
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	now := cache.options.Clock()
	makeRoom(cache.invalid, now, cache.options.MaxEntries, func(expires time.Time) time.Time { return expires })
	cache.invalid[fingerprint] = now.Add(cache.options.InvalidLifetime)
	delete(cache.valid, fingerprint)
}

// Evict forgets a credential, e.g. when the API answered that it is no
// longer valid (upstream.Options.OnUnauthenticated).
func (cache *Cache) Evict(credential upstream.Credential) {
	if cache == nil {
		return
	}
	fingerprint := credential.Fingerprint()
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	delete(cache.valid, fingerprint)
}

// makeRoom drops expired entries of a full map, then any one entry.
func makeRoom[Entry any](entries map[string]Entry, now time.Time, maxEntries int, expiry func(Entry) time.Time) {
	if len(entries) < maxEntries {
		return
	}
	for key, entry := range entries {
		if !now.Before(expiry(entry)) {
			delete(entries, key)
		}
	}
	for key := range entries {
		if len(entries) < maxEntries {
			return
		}
		delete(entries, key)
	}
}
