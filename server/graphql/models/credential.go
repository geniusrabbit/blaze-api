package models

import "time"

// CurrentCredential describes the credential that authenticated the request
// (the currentCredential query). It is written by hand, not generated: the
// schema lives in repository/account/delivery/graphql/account_credential and
// services bind the type through gqlgen autobind.
type CurrentCredential struct {
	UserID     uint64                   `json:"userID"`
	AccountID  uint64                   `json:"accountID"`
	Authorizer string                   `json:"authorizer"`
	Scopes     []DirectAccessTokenScope `json:"scopes,omitempty"`
	ExpiresAt  *time.Time               `json:"expiresAt,omitempty"`
	Audience   []string                 `json:"audience,omitempty"`
}
