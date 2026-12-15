package appinit

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"strings"
	"time"

	"github.com/ory/fosite"
	"github.com/ory/fosite/compose"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/geniusrabbit/blaze-api/example/api/cmd/api/appcontext"
	"github.com/geniusrabbit/blaze-api/example/api/internal/domain"
	"github.com/geniusrabbit/blaze-api/pkg/auth/jwt"
	"github.com/geniusrabbit/blaze-api/pkg/auth/oauth2/authserver"
	"github.com/geniusrabbit/blaze-api/pkg/auth/oauth2/serverprovider"
	"github.com/geniusrabbit/blaze-api/pkg/auth/tokenextractor"
	"github.com/geniusrabbit/blaze-api/pkg/cache"
	"github.com/geniusrabbit/blaze-api/pkg/cache/dummy"
	"github.com/geniusrabbit/blaze-api/pkg/cache/memory"
	"github.com/geniusrabbit/blaze-api/pkg/cache/redis"
	authclientrepo "github.com/geniusrabbit/blaze-api/repository/authclient/repository"
	"github.com/geniusrabbit/blaze-api/repository/user"
)

type oauthUserAccessor struct {
	email    user.EmailRepository[*domain.User]
	password user.PasswordRepository[*domain.User]
}

func (a oauthUserAccessor) GetByEmail(ctx context.Context, email string) (user.Model, error) {
	return a.email.GetByEmail(ctx, email)
}

func (a oauthUserAccessor) GetByPassword(ctx context.Context, userID uint64, password string) (user.Model, error) {
	return a.password.GetByPassword(ctx, userID, password)
}

// Auth new provider
func Auth(ctx context.Context, conf *appcontext.ConfigType, masterDatabase *gorm.DB, deps *Deps) (fosite.OAuth2Provider, *serverprovider.DatabaseStorage, *jwt.Provider) {
	oauth2config := &fosite.Config{
		// HMAC key of the opaque access, refresh and authorization codes
		GlobalSecret: deriveKey(conf.OAuth2.Secret, "oauth2-hmac"),
		// OAuth 2.1: public clients (MCP connectors, native apps) need PKCE S256
		EnforcePKCEForPublicClients:    true,
		EnablePKCEPlainChallengeMethod: false,
		AccessTokenLifespan:            conf.OAuth2.AccessTokenLifespan,
		RefreshTokenLifespan:           conf.OAuth2.RefreshTokenLifespan,
		AuthorizeCodeLifespan:          conf.OAuth2.AuthorizeCodeLifespan,
		HashCost:                       conf.OAuth2.HashCost,
		DisableRefreshTokenValidation:  conf.OAuth2.DisableRefreshTokenValidation,
		SendDebugMessagesToClients:     conf.OAuth2.SendDebugMessagesToClients,
	}
	sessionCache := newCache(ctx, conf.OAuth2.CacheConnect, conf.OAuth2.CacheLifetime)
	authclientrepo.SetDefaultSessionCache(sessionCache)
	oauth2storage := serverprovider.NewDatabaseStorage(
		masterDatabase,
		oauthUserAccessor{email: deps.UserModule.Repo, password: deps.UserModule.Repo},
		sessionCache,
		conf.OAuth2.CacheLifetime,
	)
	oauth2provider := serverprovider.NewProvider(
		oauth2config,
		oauth2storage,
		&compose.CommonStrategy{
			CoreStrategy: compose.NewOAuth2HMACStrategy(oauth2config),
		},
		nil,
	)
	jwtProvider := &jwt.Provider{
		TokenLifetime: conf.OAuth2.AccessTokenLifespan,
		Secret:        conf.OAuth2.Secret,
		// The query parameter is accepted only for websocket handshakes
		Extractor: tokenextractor.HeaderOrWebsocketQuery("access_token"),
	}
	// Logout revocation needs a real cache (OAUTH2_CACHE_CONNECT); use Redis
	// when the API runs on several instances.
	if _, isDummy := sessionCache.(*dummy.Cache); !isDummy {
		jwtProvider.Revocation = jwt.NewCacheRevocationStore(sessionCache)
	}
	fatalError(jwtProvider.Validate(), "JWT provider (OAUTH2_SECRET)")
	return oauth2provider, oauth2storage, jwtProvider
}

// AuthServer returns the OAuth authorization server for MCP clients, or nil
// when OAUTH2_ISSUER or OAUTH2_CONSENT_URL is not set.
func AuthServer(conf *appcontext.ConfigType, provider fosite.OAuth2Provider, storage *serverprovider.DatabaseStorage, logger *zap.Logger) *authserver.Server {
	if conf.OAuth2.Issuer == "" || conf.OAuth2.ConsentURL == "" {
		return nil
	}
	server, err := authserver.New(authserver.Options{
		Issuer:     conf.OAuth2.Issuer,
		Provider:   provider,
		Storage:    storage,
		ConsentURL: conf.OAuth2.ConsentURL,
		Secret:     deriveKey(conf.OAuth2.Secret, "oauth2-authorization-request"),
		Resources:  conf.OAuth2Resources(),
		Logger:     logger,
	})
	fatalError(err, "OAuth authorization server (OAUTH2_ISSUER)")
	return server
}

// deriveKey derives a 32-byte key for one purpose from OAUTH2_SECRET.
func deriveKey(secret, purpose string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(purpose))
	return mac.Sum(nil)
}

func newCache(ctx context.Context, connect string, lifetime time.Duration) cache.Client {
	switch {
	case connect == ":memory:":
		cacheObj, err := memory.NewTimeout(ctx, lifetime)
		fatalError(err, "memory cache")
		return cacheObj
	case connect == ":dummy:" || connect == "":
		return dummy.New()
	case strings.HasPrefix(connect, "redis://"):
		cli, err := redis.NewByURL(connect)
		if err != nil {
			panic(err)
		}
		return cli
	default:
		return dummy.New()
	}
}
