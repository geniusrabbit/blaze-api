package mcpkit

import (
	"context"
	"errors"
	"runtime/debug"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.uber.org/zap"

	"github.com/geniusrabbit/blaze-api/mcp/mcpauth"
	"github.com/geniusrabbit/blaze-api/mcp/requestctx"
	"github.com/geniusrabbit/blaze-api/mcp/upstream"
)

const (
	methodCallTool  = "tools/call"
	methodListTools = "tools/list"
	textNoPrincipal = "The request carries no verified credential. Do not retry."
)

func isToolError(err error) bool {
	var toolError *ToolError
	return errors.As(err, &toolError)
}

func (server *Server) middleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, request mcp.Request) (result mcp.Result, err error) {
		if method == methodListTools {
			result, err = next(ctx, method, request)
			if err == nil {
				result = server.filterTools(request, result)
			}
			return result, err
		}
		if method != methodCallTool {
			return server.recoverOther(ctx, next, method, request)
		}
		return server.callTool(ctx, next, request)
	}
}

func (server *Server) recoverOther(ctx context.Context, next mcp.MethodHandler, method string, request mcp.Request) (result mcp.Result, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			server.options.Logger.Error("panic in MCP method",
				zap.String("request_id", requestctx.RequestID(ctx)), zap.String("method", method),
				zap.String("stack", string(debug.Stack())))
			result, err = nil, errors.New("internal error")
		}
	}()
	return next(ctx, method, request)
}

// callTool has named results: a deferred recover can replace the answer
// only by assigning them.
func (server *Server) callTool(ctx context.Context, next mcp.MethodHandler, request mcp.Request) (result mcp.Result, err error) {
	started := time.Now()
	toolName := callToolName(request)
	access, registered := server.toolAccess(toolName)
	principal, verified := mcpauth.PrincipalFromTokenInfo(tokenInfo(request))
	outcome := "ok"
	defer func() {
		if recovered := recover(); recovered != nil {
			server.options.Logger.Error("panic in tool",
				zap.String("request_id", requestctx.RequestID(ctx)), zap.String("tool", toolName),
				zap.String("stack", string(debug.Stack())))
			result, err = errorResult(fallbackError(access)), nil
			outcome = "panic"
		}
		metricLabel := toolName
		if !registered {
			// Client-chosen names must not create metric series.
			metricLabel = "unknown"
		}
		server.metrics.observe(metricLabel, outcome, time.Since(started))
		server.logCall(ctx, toolName, principal, outcome, time.Since(started))
	}()

	if !verified {
		// A deployment defect: the handler is mounted without the bearer
		// middleware. Never run a tool for an unknown caller.
		server.options.Logger.Error("tool call without a verified principal",
			zap.String("request_id", requestctx.RequestID(ctx)), zap.String("tool", toolName))
		outcome = string(CodeUnauthenticated)
		return errorResult(&ToolError{Code: CodeUnauthenticated, Message: textNoPrincipal}), nil
	}
	if registered && !principal.HasScope(access.Scope()) {
		outcome = string(CodePermissionDenied)
		return errorResult(&ToolError{Code: CodePermissionDenied, Message: textScopeDenied}), nil
	}

	removeAuthorization(request)
	ctx = upstream.WithCredential(ctx, principal.Credential)
	ctx, cancel := context.WithTimeout(ctx, server.options.ToolTimeout)
	defer cancel()

	result, err = next(ctx, methodCallTool, request)
	if err != nil {
		if !registered {
			// Unknown tool: keep the protocol error.
			outcome = "unknown_tool"
			return nil, err
		}
		// The SDK failed after the handler (e.g. the output did not encode).
		server.options.Logger.Warn("tool result failed",
			zap.String("request_id", requestctx.RequestID(ctx)), zap.String("tool", toolName), zap.Error(err))
		toolError := fallbackError(access)
		outcome = string(toolError.Code)
		return errorResult(toolError), nil
	}
	if callResult, ok := result.(*mcp.CallToolResult); ok && callResult != nil && callResult.IsError {
		normalised := server.normalise(callResult, access)
		outcome = errorCodeOf(normalised)
		return normalised, nil
	}
	return result, nil
}

// normalise keeps a result written by toolErrorOf and replaces any other
// error result (the SDK's own texts) by a coded one. The SDK's input
// validation names only the caller's own input, so it is kept.
func (server *Server) normalise(result *mcp.CallToolResult, access Access) *mcp.CallToolResult {
	text := contentText(result)
	if strings.HasPrefix(text, "error_code=") {
		return result
	}
	if strings.HasPrefix(text, `validating "arguments"`) {
		return errorResult(&ToolError{Code: CodeInvalidArgument, Message: text})
	}
	return errorResult(fallbackError(access))
}

func (server *Server) filterTools(request mcp.Request, result mcp.Result) mcp.Result {
	listed, ok := result.(*mcp.ListToolsResult)
	if !ok || listed == nil {
		return result
	}
	principal, verified := mcpauth.PrincipalFromTokenInfo(tokenInfo(request))
	if !verified || principal.Scopes == nil {
		return result
	}
	filtered := *listed
	filtered.Tools = make([]*mcp.Tool, 0, len(listed.Tools))
	for _, tool := range listed.Tools {
		access, registered := server.toolAccess(tool.Name)
		if !registered || principal.HasScope(access.Scope()) {
			filtered.Tools = append(filtered.Tools, tool)
		}
	}
	return &filtered
}

func (server *Server) logCall(ctx context.Context, toolName string, principal mcpauth.Principal, outcome string, duration time.Duration) {
	server.options.Logger.Info("tool call",
		zap.String("request_id", requestctx.RequestID(ctx)),
		zap.String("tool", toolName),
		zap.Uint64("user_id", principal.UserID),
		zap.Uint64("account_id", principal.AccountID),
		zap.String("authorizer", principal.Authorizer),
		zap.String("outcome", outcome),
		zap.Duration("duration", duration),
	)
}

func callToolName(request mcp.Request) string {
	if call, ok := request.(*mcp.CallToolRequest); ok && call.Params != nil {
		return call.Params.Name
	}
	return ""
}

func tokenInfo(request mcp.Request) *sdkTokenInfo {
	if extra := request.GetExtra(); extra != nil {
		return extra.TokenInfo
	}
	return nil
}

func removeAuthorization(request mcp.Request) {
	if extra := request.GetExtra(); extra != nil && extra.Header != nil {
		extra.Header = extra.Header.Clone()
		extra.Header.Del("Authorization")
	}
}

func contentText(result *mcp.CallToolResult) string {
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			return text.Text
		}
	}
	return ""
}

func errorCodeOf(result *mcp.CallToolResult) string {
	code, _, _ := strings.Cut(strings.TrimPrefix(contentText(result), "error_code="), "\n")
	return code
}
