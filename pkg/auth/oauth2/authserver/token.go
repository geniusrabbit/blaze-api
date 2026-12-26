package authserver

import (
	"mime"
	"net/http"
	"time"

	"go.uber.org/zap"

	"github.com/geniusrabbit/blaze-api/pkg/auth/oauth2/serverprovider"
)

const maxTokenRequestBytes = 64 << 10

// token serves the token endpoint: authorization code and refresh token
// grants (client credentials too, when the provider enables it). Refresh
// tokens rotate; a used or revoked one answers invalid_grant.
func (server *Server) token(writer http.ResponseWriter, request *http.Request) {
	request.Body = http.MaxBytesReader(writer, request.Body, maxTokenRequestBytes)
	if refuseClientAssertion(writer, request) {
		return
	}
	ctx := serverprovider.NewContext(request.Context())
	grantSession := serverprovider.NewSession(ctx, "", "", "", time.Time{}, "", time.Time{})
	accessRequest, err := server.options.Provider.NewAccessRequest(ctx, request, grantSession)
	if err != nil {
		server.options.Logger.Debug("token request refused", zap.Error(err))
		server.options.Provider.WriteAccessError(ctx, writer, accessRequest, err)
		return
	}
	response, err := server.options.Provider.NewAccessResponse(ctx, accessRequest)
	if err != nil {
		server.options.Logger.Debug("token response", zap.Error(err))
		server.options.Provider.WriteAccessError(ctx, writer, accessRequest, err)
		return
	}
	server.options.Provider.WriteAccessResponse(ctx, writer, accessRequest, response)
}

// revoke serves token revocation (RFC 7009).
func (server *Server) revoke(writer http.ResponseWriter, request *http.Request) {
	request.Body = http.MaxBytesReader(writer, request.Body, maxTokenRequestBytes)
	if refuseClientAssertion(writer, request) {
		return
	}
	ctx := serverprovider.NewContext(request.Context())
	err := server.options.Provider.NewRevocationRequest(ctx, request)
	server.options.Provider.WriteRevocationResponse(ctx, writer, err)
}

// refuseClientAssertion answers invalid_client to JWT client authentication
// (private_key_jwt), which this server does not offer. fosite parses such
// assertions with go-jose v3, whose parser can panic on crafted input
// (GO-2026-6810, GO-2026-6812, GO-2026-6813, no fixed v3 release), so they
// are refused before fosite sees them. Only URL-encoded bodies are accepted
// (RFC 6749, RFC 7009): fosite also reads multipart ones, which ParseForm
// skips, so an assertion in a multipart body would go unnoticed here.
func refuseClientAssertion(writer http.ResponseWriter, request *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err == nil {
		err = request.ParseForm()
	}
	if err != nil || mediaType != "application/x-www-form-urlencoded" {
		writeError(writer, http.StatusBadRequest, "invalid_request", "The body must be form-encoded.")
		return true
	}
	if request.PostForm.Has("client_assertion") || request.PostForm.Has("client_assertion_type") ||
		request.URL.Query().Has("client_assertion") {
		writeError(writer, http.StatusUnauthorized, "invalid_client", "Client assertions are not supported.")
		return true
	}
	return false
}
