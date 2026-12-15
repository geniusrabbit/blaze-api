package authserver

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"go.uber.org/zap"
	"golang.org/x/crypto/bcrypt"

	"github.com/geniusrabbit/blaze-api/repository/authclient"
)

const (
	authMethodNone        = "none"
	authMethodSecretBasic = "client_secret_basic"
	authMethodSecretPost  = "client_secret_post"

	maxRegistrationBytes = 16 << 10
	maxRedirectURIs      = 10
	maxRedirectURIBytes  = 2048
	maxClientNameBytes   = 200
)

// RegistrationRequest is the client metadata of dynamic client
// registration (RFC 7591) that this server reads.
type RegistrationRequest struct {
	RedirectURIs            []string `json:"redirect_uris"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method,omitempty"`
	GrantTypes              []string `json:"grant_types,omitempty"`
	ResponseTypes           []string `json:"response_types,omitempty"`
	ClientName              string   `json:"client_name,omitempty"`
	ClientURI               string   `json:"client_uri,omitempty"`
	Scope                   string   `json:"scope,omitempty"`
}

// RegistrationResponse is the answer of a successful registration.
type RegistrationResponse struct {
	ClientID                string   `json:"client_id"`
	ClientSecret            string   `json:"client_secret,omitempty"`
	ClientIDIssuedAt        int64    `json:"client_id_issued_at"`
	ClientSecretExpiresAt   *int64   `json:"client_secret_expires_at,omitempty"`
	RedirectURIs            []string `json:"redirect_uris"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	ClientName              string   `json:"client_name,omitempty"`
	Scope                   string   `json:"scope"`
}

// register serves dynamic client registration. Registration is open, as
// MCP clients expect: rate limit the path at the edge.
func (server *Server) register(writer http.ResponseWriter, request *http.Request) {
	var metadata RegistrationRequest
	decoder := json.NewDecoder(http.MaxBytesReader(writer, request.Body, maxRegistrationBytes))
	if err := decoder.Decode(&metadata); err != nil {
		writeError(writer, http.StatusBadRequest, "invalid_client_metadata", "The body must be a JSON object.")
		return
	}
	client, response, code, description := server.newRegisteredClient(metadata)
	if code != "" {
		writeError(writer, http.StatusBadRequest, code, description)
		return
	}
	if err := server.options.Storage.CreateClient(request.Context(), client); err != nil {
		server.options.Logger.Error("client registration", zap.Error(err))
		writeError(writer, http.StatusInternalServerError, "server_error", "The client could not be registered.")
		return
	}
	writer.Header().Set("Cache-Control", "no-store")
	writeJSON(writer, http.StatusCreated, response)
}

// newRegisteredClient validates the metadata and builds the stored client
// and the answer. A non-empty code is the RFC 7591 error.
func (server *Server) newRegisteredClient(metadata RegistrationRequest) (*authclient.AuthClient, *RegistrationResponse, string, string) {
	if len(metadata.RedirectURIs) == 0 || len(metadata.RedirectURIs) > maxRedirectURIs {
		return nil, nil, "invalid_redirect_uri", "Give one to ten redirect_uris."
	}
	for _, redirectURI := range metadata.RedirectURIs {
		if !validRedirectURI(redirectURI) {
			return nil, nil, "invalid_redirect_uri", "Redirect URIs must be https, http on a loopback address, or a private-use scheme, without fragment."
		}
	}
	authMethod := metadata.TokenEndpointAuthMethod
	if authMethod == "" {
		authMethod = authMethodSecretBasic // the RFC 7591 default
	}
	if !slices.Contains(tokenEndpointAuthMethods, authMethod) {
		return nil, nil, "invalid_client_metadata", "Supported token_endpoint_auth_method values: none, client_secret_basic, client_secret_post."
	}
	grantTypes := metadata.GrantTypes
	if len(grantTypes) == 0 {
		grantTypes = []string{grantAuthorizationCode}
	}
	for _, grantType := range grantTypes {
		if grantType != grantAuthorizationCode && grantType != grantRefreshToken {
			return nil, nil, "invalid_client_metadata", "Supported grant_types: authorization_code, refresh_token."
		}
	}
	responseTypes := metadata.ResponseTypes
	if len(responseTypes) == 0 {
		responseTypes = []string{"code"}
	}
	if len(responseTypes) != 1 || responseTypes[0] != "code" {
		return nil, nil, "invalid_client_metadata", "Supported response_types: code."
	}
	scopes := server.clients.scopes
	if metadata.Scope != "" {
		scopes = nil
		for _, scope := range strings.Fields(metadata.Scope) {
			if !slices.Contains(server.clients.scopes, scope) {
				return nil, nil, "invalid_client_metadata", "Unknown scope: " + scope
			}
			scopes = append(scopes, scope)
		}
	}
	name := metadata.ClientName
	if len(name) > maxClientNameBytes {
		name = name[:maxClientNameBytes]
	}

	now := server.now()
	client := &authclient.AuthClient{
		ID:            "dcr_" + randomHex(16),
		Title:         name,
		RedirectURIs:  metadata.RedirectURIs,
		GrantTypes:    grantTypes,
		ResponseTypes: responseTypes,
		Scope:         strings.Join(scopes, " "),
		Audience:      server.clients.audience,
		Public:        authMethod == authMethodNone,
		ExpiresAt:     now.Add(server.options.RegisteredClientLifetime),
	}
	response := &RegistrationResponse{
		ClientID:                client.ID,
		ClientIDIssuedAt:        now.Unix(),
		RedirectURIs:            metadata.RedirectURIs,
		TokenEndpointAuthMethod: authMethod,
		GrantTypes:              grantTypes,
		ResponseTypes:           responseTypes,
		ClientName:              name,
		Scope:                   client.Scope,
	}
	if !client.Public {
		secret := randomHex(32)
		hashed, err := bcrypt.GenerateFromPassword([]byte(secret), bcrypt.DefaultCost)
		if err != nil {
			return nil, nil, "server_error", "The client could not be registered."
		}
		client.Secret = string(hashed)
		never := int64(0)
		response.ClientSecret, response.ClientSecretExpiresAt = secret, &never
	}
	return client, response, "", ""
}

// validRedirectURI accepts https, http on a loopback host (any port, RFC
// 8252) and private-use schemes of native apps (e.g. cursor://).
func validRedirectURI(raw string) bool {
	if len(raw) > maxRedirectURIBytes {
		return false
	}
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() || parsed.Fragment != "" || parsed.User != nil {
		return false
	}
	switch strings.ToLower(parsed.Scheme) {
	case "https":
		return parsed.Host != ""
	case "http":
		return isLoopbackHost(parsed.Hostname())
	case "javascript", "data", "file", "vbscript", "about", "blob", "ftp", "ws", "wss":
		return false
	default:
		return true
	}
}

func randomHex(size int) string {
	buffer := make([]byte, size)
	_, _ = rand.Read(buffer)
	return hex.EncodeToString(buffer)
}
