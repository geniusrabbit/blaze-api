package oauth2

import (
	"slices"
	"testing"
)

func TestCredentialScopes(t *testing.T) {
	if scopes := credentialScopes([]string{"offline"}); scopes != nil {
		t.Errorf("a grant without API scopes must stay unlimited: %v", scopes)
	}
	if scopes := credentialScopes([]string{"read", "offline_access"}); !slices.Equal(scopes, []string{"read"}) {
		t.Errorf("read grant: %v", scopes)
	}
	if scopes := credentialScopes([]string{"read", "write"}); !slices.Equal(scopes, []string{"read", "write"}) {
		t.Errorf("read and write grant: %v", scopes)
	}
}
