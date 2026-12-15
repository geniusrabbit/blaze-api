package upstream

import (
	"errors"
	"testing"

	"github.com/Khan/genqlient/graphql"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

func coded(code, message string) *gqlerror.Error {
	return &gqlerror.Error{Message: message, Extensions: map[string]any{"code": code}}
}

func TestKinds(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
		want Kind
	}{
		{"code unauthenticated", gqlerror.List{coded("UNAUTHENTICATED", "x")}, KindUnauthenticated},
		{"code forbidden", gqlerror.List{coded("FORBIDDEN", "x")}, KindPermissionDenied},
		{"code scope", gqlerror.List{coded("API_KEY_SCOPE", "x")}, KindPermissionDenied},
		{"code not found", gqlerror.List{coded("NOT_FOUND", "x")}, KindNotFound},
		{"legacy message", gqlerror.List{{Message: "no correct account: authorization required"}}, KindUnauthenticated},
		{"legacy forbidden", gqlerror.List{{Message: "campaign [update]: access forbidden"}}, KindPermissionDenied},
		{"unauthenticated wins", gqlerror.List{coded("FORBIDDEN", "x"), coded("UNAUTHENTICATED", "y")}, KindUnauthenticated},
		{"mixed", gqlerror.List{coded("FORBIDDEN", "x"), coded("NOT_FOUND", "y")}, KindUpstreamUnavailable},
		{"internal", gqlerror.List{{Message: "internal system error"}}, KindUpstreamUnavailable},
		{"http 401", &graphql.HTTPError{StatusCode: 401}, KindUnauthenticated},
		{"http 502", &graphql.HTTPError{StatusCode: 502}, KindUpstreamUnavailable},
		{"network", errors.New("dial tcp: refused"), KindUpstreamUnavailable},
	}
	for _, tc := range cases {
		if got := classify("op", tc.err).Kind; got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestSchemaMismatch(t *testing.T) {
	t.Parallel()

	err := classify("op", &graphql.HTTPError{StatusCode: 422, Response: graphql.Response{
		Errors: gqlerror.List{coded("GRAPHQL_VALIDATION_FAILED", `Cannot query field "currentCredential"`)},
	}})
	if !IsSchemaMismatch(err) {
		t.Fatalf("not a schema mismatch: %+v", err)
	}
	if IsSchemaMismatch(classify("op", gqlerror.List{coded("FORBIDDEN", "x")})) {
		t.Fatal("forbidden is not a schema mismatch")
	}
}

func TestErrorTextHidesUpstreamMessage(t *testing.T) {
	t.Parallel()

	err := classify("ListThings", gqlerror.List{{Message: "pq: relation secret_table does not exist"}})
	if err.Error() != "upstream ListThings: upstream_unavailable" {
		t.Fatalf("text = %q", err.Error())
	}
}
