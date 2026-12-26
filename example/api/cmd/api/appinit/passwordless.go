package appinit

import (
	"strings"

	"github.com/geniusrabbit/blaze-api/example/api/cmd/api/appcontext"
	"github.com/geniusrabbit/blaze-api/example/api/internal/server/graphql/wiring"
	"github.com/geniusrabbit/blaze-api/pkg/auth/jwt"
	accountlogin "github.com/geniusrabbit/blaze-api/repository/account/delivery/graphql/account_login"
	logincodegraphql "github.com/geniusrabbit/blaze-api/repository/logincode/delivery/graphql/login_code"
	logincoderepo "github.com/geniusrabbit/blaze-api/repository/logincode/repository"
	logincodeuc "github.com/geniusrabbit/blaze-api/repository/logincode/usecase"
	passkeygraphql "github.com/geniusrabbit/blaze-api/repository/passkey/delivery/graphql/passkey"
	passkeyrepo "github.com/geniusrabbit/blaze-api/repository/passkey/repository"
	passkeyuc "github.com/geniusrabbit/blaze-api/repository/passkey/usecase"
)

// Passwordless wires the login by an emailed code and by passkeys. Codes need
// a messanger in the context (messanger.WithMessanger); passkeys are off
// until PASSKEY_RP_ID is set.
func Passwordless(conf *appcontext.ConfigType, provider *jwt.Provider, deps *Deps) wiring.Option {
	sessions := accountlogin.NewSessionIssuer(provider, deps.AccountRepo)

	codes, err := logincodeuc.New(logincodeuc.Config[*UserType]{
		Codes:  logincoderepo.New(),
		Users:  deps.UserModule.Repo,
		Secret: []byte(conf.OAuth2.Secret),
	})
	fatalError(err, "login codes (OAUTH2_SECRET)")

	var passkeys wiring.PasskeyHandler
	if conf.Passkey.RPID != "" {
		usecase, err := passkeyuc.New(passkeyuc.Config[*UserType]{
			Passkeys: passkeyrepo.New(),
			Users:    deps.UserModule.Repo,
			RPID:     conf.Passkey.RPID,
			RPName:   conf.Passkey.RPName,
			Origins:  strings.FieldsFunc(conf.Passkey.Origins, func(r rune) bool { return r == ',' || r == ' ' }),
		})
		fatalError(err, "passkeys (PASSKEY_RP_ID, PASSKEY_ORIGINS)")
		passkeys = passkeygraphql.New(usecase, sessions)
	}
	return wiring.WithPasswordlessHandlers(logincodegraphql.New(codes, sessions), passkeys)
}
