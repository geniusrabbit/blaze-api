package authserver

import (
	"encoding/json"
	"net/http"
)

// Metadata is the authorization server metadata (RFC 8414) with the fields
// MCP clients read.
type Metadata struct {
	Issuer                                     string   `json:"issuer"`
	AuthorizationEndpoint                      string   `json:"authorization_endpoint"`
	TokenEndpoint                              string   `json:"token_endpoint"`
	RegistrationEndpoint                       string   `json:"registration_endpoint,omitempty"`
	RevocationEndpoint                         string   `json:"revocation_endpoint"`
	ScopesSupported                            []string `json:"scopes_supported"`
	ResponseTypesSupported                     []string `json:"response_types_supported"`
	ResponseModesSupported                     []string `json:"response_modes_supported"`
	GrantTypesSupported                        []string `json:"grant_types_supported"`
	TokenEndpointAuthMethodsSupported          []string `json:"token_endpoint_auth_methods_supported"`
	RevocationEndpointAuthMethodsSupported     []string `json:"revocation_endpoint_auth_methods_supported"`
	CodeChallengeMethodsSupported              []string `json:"code_challenge_methods_supported"`
	ClientIDMetadataDocumentSupported          bool     `json:"client_id_metadata_document_supported"`
	AuthorizationResponseIssParameterSupported bool     `json:"authorization_response_iss_parameter_supported"`
	ServiceDocumentation                       string   `json:"service_documentation,omitempty"`
}

var tokenEndpointAuthMethods = []string{authMethodNone, authMethodSecretBasic, authMethodSecretPost}

// Metadata returns the document served at MetadataPath.
func (server *Server) Metadata() Metadata {
	metadata := Metadata{
		Issuer:                                     server.issuer.String(),
		AuthorizationEndpoint:                      server.endpoint("/authorize"),
		TokenEndpoint:                              server.endpoint("/token"),
		RevocationEndpoint:                         server.endpoint("/revoke"),
		ScopesSupported:                            append(append([]string{}, server.options.ScopesSupported...), ScopeOfflineAccess),
		ResponseTypesSupported:                     []string{"code"},
		ResponseModesSupported:                     []string{"query"},
		GrantTypesSupported:                        []string{grantAuthorizationCode, grantRefreshToken},
		TokenEndpointAuthMethodsSupported:          tokenEndpointAuthMethods,
		RevocationEndpointAuthMethodsSupported:     tokenEndpointAuthMethods,
		CodeChallengeMethodsSupported:              []string{"S256"},
		ClientIDMetadataDocumentSupported:          !server.options.DisableClientMetadataDocuments,
		AuthorizationResponseIssParameterSupported: true,
		ServiceDocumentation:                       server.options.ServiceDocumentation,
	}
	if !server.options.DisableRegistration {
		metadata.RegistrationEndpoint = server.endpoint("/register")
	}
	return metadata
}

func (server *Server) metadata(writer http.ResponseWriter, _ *http.Request) {
	writer.Header().Set("Cache-Control", "public, max-age=3600")
	writeJSON(writer, http.StatusOK, server.Metadata())
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}

// oauthError is the error answer of the JSON endpoints (RFC 6749 section 5.2).
type oauthError struct {
	Error       string `json:"error"`
	Description string `json:"error_description,omitempty"`
}

func writeError(writer http.ResponseWriter, status int, code, description string) {
	writer.Header().Set("Cache-Control", "no-store")
	writeJSON(writer, status, oauthError{Error: code, Description: description})
}
