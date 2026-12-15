package authserver

import (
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
	ctx := serverprovider.NewContext(request.Context())
	err := server.options.Provider.NewRevocationRequest(ctx, request)
	server.options.Provider.WriteRevocationResponse(ctx, writer, err)
}
