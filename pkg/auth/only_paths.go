package auth

import (
	"net/http"
	"slices"
)

// OnlyPaths limits an authorizer to requests whose URL path is one of paths.
// On any other path the credential is ignored (no session, no error), so the
// next authorizer can try it. Use it to accept API keys on /graphql only:
//
//	auth.OnlyPaths(accountauth.NewDirectTokenAuthorizer(loader, tokens), "/graphql")
func OnlyPaths[User IsNillable, Account IsNillable](authorizer Authorizer[User, Account], paths ...string) Authorizer[User, Account] {
	if authorizer == nil {
		return nil
	}
	return pathAuthorizer[User, Account]{Authorizer: authorizer, paths: slices.Clone(paths)}
}

type pathAuthorizer[User IsNillable, Account IsNillable] struct {
	Authorizer[User, Account]
	paths []string
}

func (authorizer pathAuthorizer[User, Account]) Authorize(w http.ResponseWriter, r *http.Request) (string, User, Account, error) {
	if !slices.Contains(authorizer.paths, r.URL.Path) {
		var (
			zeroUser    User
			zeroAccount Account
		)
		return "", zeroUser, zeroAccount, nil
	}
	return authorizer.Authorizer.Authorize(w, r)
}
