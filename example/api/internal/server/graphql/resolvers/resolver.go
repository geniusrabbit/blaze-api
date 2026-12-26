package resolvers

import (
	"github.com/geniusrabbit/blaze-api/example/api/internal/server/graphql/wiring"
	"github.com/geniusrabbit/blaze-api/pkg/auth/jwt"
	accountgraphql "github.com/geniusrabbit/blaze-api/repository/account/delivery/graphql"
	authclientgraphql "github.com/geniusrabbit/blaze-api/repository/authclient/delivery/graphql"
	datokengraphql "github.com/geniusrabbit/blaze-api/repository/directaccesstoken/delivery/graphql"
	historyloggraphql "github.com/geniusrabbit/blaze-api/repository/historylog/delivery/graphql"
	"github.com/geniusrabbit/blaze-api/repository/option"
	optiongraphql "github.com/geniusrabbit/blaze-api/repository/option/delivery/graphql"
	rbacgraphql "github.com/geniusrabbit/blaze-api/repository/rbac/delivery/graphql"
	socialaccountgraphql "github.com/geniusrabbit/blaze-api/repository/socialaccount/delivery/graphql"
)

// Resolver is example/api GraphQL root with extended Account schema types.
type Resolver struct {
	users             wiring.UserQueryResolver
	accAuth           accountgraphql.AuthQueryHandler
	loginHandler      wiring.EmailPasswordLoginHandler
	loginCodes        wiring.LoginCodeHandler
	passkeys          wiring.PasskeyHandler
	accounts          wiring.AccountQueryHandler
	members           accountgraphql.MemberQueryHandler
	socAccounts       *socialaccountgraphql.QueryResolver
	roles             *rbacgraphql.QueryResolver
	authclients       *authclientgraphql.QueryResolver
	authsessions      *authclientgraphql.SessionQueryResolver
	historylogs       *historyloggraphql.QueryResolver
	options           *optiongraphql.QueryResolver
	directaccesstoken *datokengraphql.QueryResolver
}

// NewResolver wires the example/api GraphQL handler from explicit resolver handles.
// All custom logic (user, auth, accounts, members) must be provided by the caller.
// Standard resolvers (rbac, authclient, historylog, option, DAT) are initialized internally.
func NewResolver(
	provider *jwt.Provider,
	options option.Usecase,
	userHandler wiring.UserQueryResolver,
	authHandler accountgraphql.AuthQueryHandler,
	loginHandler wiring.EmailPasswordLoginHandler,
	loginCodes wiring.LoginCodeHandler,
	passkeys wiring.PasskeyHandler,
	accountHandler wiring.AccountQueryHandler,
	memberHandler accountgraphql.MemberQueryHandler,
) *Resolver {
	return &Resolver{
		users:             userHandler,
		accAuth:           authHandler,
		loginHandler:      loginHandler,
		loginCodes:        loginCodes,
		passkeys:          passkeys,
		accounts:          accountHandler,
		members:           memberHandler,
		socAccounts:       socialaccountgraphql.NewDefaultQueryResolver(),
		roles:             rbacgraphql.NewDefaultQueryResolver(),
		authclients:       authclientgraphql.NewDefaultQueryResolver(),
		authsessions:      authclientgraphql.NewDefaultSessionQueryResolver(),
		historylogs:       historyloggraphql.NewDefaultQueryResolver(),
		options:           optiongraphql.NewQueryResolver(options),
		directaccesstoken: datokengraphql.NewDefaultQueryResolver(),
	}
}
