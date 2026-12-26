package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/demdxx/gocast/v2"
	"github.com/demdxx/goconfig"
	"github.com/go-chi/chi/v5"
	"go.uber.org/zap"

	"github.com/geniusrabbit/blaze-api/example/api/cmd/api/appcontext"
	"github.com/geniusrabbit/blaze-api/example/api/cmd/api/appinit"
	"github.com/geniusrabbit/blaze-api/example/api/internal/domain"
	"github.com/geniusrabbit/blaze-api/example/api/internal/server"
	"github.com/geniusrabbit/blaze-api/example/api/internal/server/graphql"
	exmodels "github.com/geniusrabbit/blaze-api/example/api/internal/server/graphql/models"
	"github.com/geniusrabbit/blaze-api/example/api/internal/server/graphql/wiring"
	"github.com/geniusrabbit/blaze-api/pkg/auth"
	"github.com/geniusrabbit/blaze-api/pkg/auth/elogin/facebook"
	"github.com/geniusrabbit/blaze-api/pkg/auth/jwt"
	"github.com/geniusrabbit/blaze-api/pkg/auth/oauth2"
	"github.com/geniusrabbit/blaze-api/pkg/context/ctxlogger"
	"github.com/geniusrabbit/blaze-api/pkg/context/version"
	"github.com/geniusrabbit/blaze-api/pkg/database"
	"github.com/geniusrabbit/blaze-api/pkg/middleware"
	"github.com/geniusrabbit/blaze-api/pkg/migratedb"
	"github.com/geniusrabbit/blaze-api/pkg/permissions"
	"github.com/geniusrabbit/blaze-api/pkg/profiler"
	"github.com/geniusrabbit/blaze-api/pkg/zlogger"
	"github.com/geniusrabbit/blaze-api/repository/account"
	"github.com/geniusrabbit/blaze-api/repository/account/authorizer"
	accountgraphql "github.com/geniusrabbit/blaze-api/repository/account/delivery/graphql"
	accountlogin "github.com/geniusrabbit/blaze-api/repository/account/delivery/graphql/account_login"
	"github.com/geniusrabbit/blaze-api/repository/historylog/middleware/gormlog"
	rbacrepo "github.com/geniusrabbit/blaze-api/repository/rbac/repository"
	"github.com/geniusrabbit/blaze-api/repository/socialauth/delivery/rest"
	socautherepo "github.com/geniusrabbit/blaze-api/repository/socialauth/repository"
	socautheuse "github.com/geniusrabbit/blaze-api/repository/socialauth/usecase"
	"github.com/geniusrabbit/blaze-api/server/graphql/limits"
)

var (
	buildDate    = ""
	buildCommit  = ""
	buildVersion = "develop"
)

func init() {
	conf := &appcontext.Config
	fatalError(goconfig.Load(conf), "load config:")

	if conf.IsDebug() {
		// Secrets are masked by ConfigType.String
		fmt.Println(conf)
	}
}

// migrate applies the SQL migrations from conf.MigrationsDir. It runs in main,
// after the logger is set up; golang-migrate takes a database lock, so
// replicas starting together don't run the same migration twice.
func migrate(ctx context.Context, conf *appcontext.ConfigType) error {
	dir := strings.TrimSuffix(conf.MigrationsDir, "/")
	sources := make([]migratedb.MigrateSource, 0, 3)
	for _, name := range []string{"initial", "fixtures", "traits"} {
		sources = append(sources, migratedb.MigrateSource{
			URI:                   []string{"file://" + dir + "/" + name},
			SchemaMigrationsTable: "schema_migrations_" + name,
		})
	}
	return migratedb.Migrate(ctx, conf.System.Storage.MasterConnect, sources)
}

func initZapLogger() *zap.Logger {
	conf := &appcontext.Config
	loggerObj, err := zlogger.New(conf.ServiceName, conf.LogEncoder,
		conf.LogLevel, conf.LogAddr, zap.Fields(
			zap.String("commit", buildCommit),
			zap.String("version", buildVersion),
			zap.String("build_date", buildDate),
		))
	fatalError(err, "init logger")

	// Register global logger
	zap.ReplaceGlobals(loggerObj)

	return loggerObj
}

func main() {
	conf := &appcontext.Config
	loggerObj := initZapLogger()

	// Define cancelation context
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	ctx = version.WithContext(ctx, &version.Version{
		Version: buildVersion,
		Commit:  buildCommit,
		Date:    buildDate,
	})

	// Migrate database schemas
	if conf.MigrateOnStart {
		fatalError(migrate(ctx, conf), "migrate database")
	}

	// Profiling server of collector
	stopProfiler := profiler.Run(conf.Server.Profile.Mode,
		conf.Server.Profile.Listen, loggerObj, true)
	defer stopProfiler()

	// Establich connect to the database
	masterDatabase, slaveDatabase, err := database.ConnectMasterSlave(ctx,
		conf.System.Storage.MasterConnect,
		conf.System.Storage.SlaveConnect)
	fatalError(err, "connect to database")

	// Register callback for history log (only for modifications)
	fatalError(gormlog.Register(masterDatabase,
		gormlog.WithIgnoredTables("auth_login_code", "auth_passkey_challenge"),
	), "register history log")

	deps := appinit.NewDeps()

	// Init permission manager
	permissionManager := permissions.NewManager(masterDatabase, conf.Permissions.RoleCacheLifetime)
	appinit.InitModelPermissions(permissionManager, deps)

	// Init OAuth2 provider
	oauth2provider, oauth2storage, jwtProvider := appinit.Auth(ctx, conf, masterDatabase, deps)
	authServer := appinit.AuthServer(conf, oauth2provider, oauth2storage, loggerObj)

	// Prepare context
	ctx = ctxlogger.WithLogger(ctx, loggerObj)
	ctx = database.WithDatabase(ctx, masterDatabase, slaveDatabase)
	ctx = permissions.WithManager(ctx, permissionManager)

	fatalError(
		appinit.EnsureSuperuser(ctx, conf.Superuser.Email, conf.Superuser.Password, deps),
		"init superuser")

	httpConf := conf.Server.HTTP
	httpServer := server.HTTPServer{
		Config: server.Config{
			ReadTimeout:       httpConf.ReadTimeout,
			WriteTimeout:      httpConf.WriteTimeout,
			ReadHeaderTimeout: httpConf.ReadHeaderTimeout,
			IdleTimeout:       httpConf.IdleTimeout,
			ShutdownTimeout:   httpConf.ShutdownTimeout,
			MaxBodySize:       httpConf.MaxBodySize,
			CORS: middleware.CORSConfig{
				AllowedOrigins:   conf.CORSOrigins(),
				AllowCredentials: true,
			},
			GraphQLLimits: limits.Config{
				MaxComplexity: conf.Server.GraphQL.MaxComplexity,
				MaxDepth:      conf.Server.GraphQL.MaxDepth,
				MaxAliases:    conf.Server.GraphQL.MaxAliases,
				Introspection: conf.Server.GraphQL.Introspection,
			},
		},
		ReadinessChecks: []profiler.Check{
			profiler.DatabaseCheck("master", masterDatabase),
			profiler.DatabaseCheck("slave", slaveDatabase),
		},
		Logger:         loggerObj,
		JWTProvider:    jwtProvider,
		SessionManager: appinit.SessionManager(conf.Session.CookieName, conf.Session.Lifetime),
		AuthLoader:     deps.AuthLoader,
		Authorizers: []auth.Authorizer[*domain.User, *domain.Account]{
			jwt.NewAuthorizer(jwtProvider, deps.AuthLoader),
			oauth2.NewAuthorizer(oauth2provider, deps.AccountRepo),
			authorizer.NewDevTokenAuthorizer(gocast.IfThen(conf.IsDebug(), &authorizer.AuthOption{
				DevToken:     conf.Session.DevToken,
				DevUserID:    conf.Session.DevUserID,
				DevAccountID: conf.Session.DevAccountID,
			}, nil), deps.AuthLoader),
		},
		GraphqlOptions: graphql.Options{
			graphql.WithUserAccountResolvers(
				jwtProvider,
				wiring.NewExampleUserQueryResolver(deps.UserModule),
				accountgraphql.NewAuthResolver(
					jwtProvider,
					deps.AccountRepo,
					deps.AccountUC,
					rbacrepo.New(),
				),
				wiring.NewExampleAccountQueryResolver(
					wiring.ExampleAccountQueryResolverConfig{
						Users:    deps.UserModule.Core,
						Accounts: deps.AccountUC,
						Members:  deps.MemberUC,
					},
				),
				accountgraphql.NewMemberQueryResolver(
					accountgraphql.MemberQueryResolverConfig[*domain.User, *domain.Account, *exmodels.Account]{
						Accounts: deps.AccountUC,
						Members:  deps.MemberUC,
						UserRepo: deps.GraphQL.UserRepo,
					},
				),
			),
			graphql.WithUserLoginHandler(
				jwtProvider,
				accountlogin.NewEmailPasswordLogin(deps.UserModule.Repo, deps.UserModule.Repo),
				deps.AccountRepo,
			),
			appinit.Passwordless(conf, jwtProvider, deps),
		},
		ContextWrap: func(ctx context.Context) context.Context {
			ctx = ctxlogger.WithLogger(ctx, loggerObj)
			ctx = database.WithDatabase(ctx, masterDatabase, slaveDatabase)
			ctx = permissions.WithManager(ctx, permissionManager)
			return ctx
		},
		InitWrap: func(mux *chi.Mux) {
			if authServer != nil {
				// OAuth for MCP clients: metadata, authorize, token, register
				handler := authServer.Handler()
				for _, path := range authServer.Paths() {
					mux.Handle(path, handler)
				}
			}
			if conf.SocialAuth.Facebook.IsValid() {
				oa2conf := conf.SocialAuth.Facebook.OAuth2Config("facebook")
				mux.Handle("/auth/facebook/*",
					rest.NewWrapper(facebook.NewFacebookConfig(oa2conf),
						rest.WithSessionProvider(jwtProvider),
						rest.WithLinkSessionLoader(deps.AuthLoader),
						rest.WithAccountResolver(func(ctx context.Context, filter *account.Filter) ([]*domain.Account, error) {
							return deps.AccountRepo.FetchList(ctx, filter)
						}),
						rest.WithSocialAuthUsecase(socautheuse.New(
							socautherepo.New(),
							deps.UserModule.Repo,
						)),
					).HandleWrapper("/auth/facebook"),
				)
			}
		},
	}
	fatalError(httpServer.Run(ctx, conf.Server.HTTP.Listen), "HTTP server")
}

func fatalError(err error, msgs ...any) {
	if err != nil {
		log.Fatalln(append(msgs, err)...)
	}
}
