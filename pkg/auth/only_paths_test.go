package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOnlyPaths(t *testing.T) {
	t.Parallel()

	keyAuthorizer := OnlyPaths[*testIdentity, *testIdentity](testAuthorizer{code: "directtoken", user: &testIdentity{}}, "/graphql")
	if keyAuthorizer.AuthorizerCode() != "directtoken" {
		t.Fatalf("code = %q, want the wrapped authorizer's", keyAuthorizer.AuthorizerCode())
	}

	token, user, _, err := keyAuthorizer.Authorize(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/graphql", nil))
	if err != nil || token == "" || user == nil {
		t.Fatalf("/graphql: token = %q, user = %v, err = %v", token, user, err)
	}

	token, user, _, err = keyAuthorizer.Authorize(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/auth/facebook/callback", nil))
	if err != nil || token != "" || user != nil {
		t.Fatalf("other path: token = %q, user = %v, err = %v", token, user, err)
	}

	if OnlyPaths[*testIdentity, *testIdentity](nil, "/graphql") != nil {
		t.Fatal("a nil authorizer must stay nil so NewAuthorizeWrapper drops it")
	}
}
