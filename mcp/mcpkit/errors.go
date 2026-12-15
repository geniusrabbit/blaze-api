package mcpkit

import (
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/geniusrabbit/blaze-api/mcp/upstream"
)

// Code is the machine-readable reason of a tool error. A tool error's text
// starts with "error_code=<code>", so a model can branch on it.
type Code string

// Tool error codes.
const (
	CodeInvalidArgument     Code = "invalid_argument"
	CodeNotFound            Code = "not_found"
	CodePermissionDenied    Code = "permission_denied"
	CodeUnauthenticated     Code = "unauthenticated"
	CodeUpstreamUnavailable Code = "upstream_unavailable"
	// CodeWriteOutcomeUnknown: a write tool failed after its mutation may
	// have been sent; the model must check the state before retrying.
	CodeWriteOutcomeUnknown Code = "write_outcome_unknown"
)

// Fixed texts. Upstream messages never reach a tool result: they may echo
// input or internals, and text from the API is data, not instructions.
const (
	textUnauthenticated = "The credential is not valid any more. Ask the user to reconnect. Do not retry."
	textPermission      = "The user's role or the key's scope does not allow this. Do not retry."
	textScopeDenied     = "This credential does not allow this tool. Ask the user for a key or sign-in with the needed access. Do not retry."
	textNotFound        = "The object does not exist or is not visible to this user."
	textInvalidArgument = "The API rejected the input. Check the arguments."
	textUnavailable     = "The service is temporarily unavailable. Try again later."
	textWriteUnknown    = "The change may or may not have been applied. Read the current state before trying again."
)

// ToolError is an error a tool handler returns to answer with a specific
// code and text. Any other error is replaced by a fixed text.
type ToolError struct {
	Code    Code
	Message string
}

func (toolError *ToolError) Error() string {
	return "error_code=" + string(toolError.Code) + "\n" + toolError.Message
}

// Errorf returns a ToolError. The message must not contain data from the
// API or from the tool input; it is shown to the model as instructions.
func Errorf(code Code, format string, args ...any) error {
	return &ToolError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// InvalidArgument is a shortcut for Errorf(CodeInvalidArgument, ...).
func InvalidArgument(format string, args ...any) error {
	return Errorf(CodeInvalidArgument, format, args...)
}

// toolErrorOf maps any handler error to a ToolError.
func toolErrorOf(err error, access Access) *ToolError {
	var toolError *ToolError
	if errors.As(err, &toolError) {
		return toolError
	}
	switch upstream.KindOf(err) {
	case upstream.KindUnauthenticated:
		return &ToolError{Code: CodeUnauthenticated, Message: textUnauthenticated}
	case upstream.KindPermissionDenied:
		return &ToolError{Code: CodePermissionDenied, Message: textPermission}
	case upstream.KindNotFound:
		return &ToolError{Code: CodeNotFound, Message: textNotFound}
	case upstream.KindInvalidArgument:
		return &ToolError{Code: CodeInvalidArgument, Message: textInvalidArgument}
	}
	return fallbackError(access)
}

func fallbackError(access Access) *ToolError {
	if access == Write {
		return &ToolError{Code: CodeWriteOutcomeUnknown, Message: textWriteUnknown}
	}
	return &ToolError{Code: CodeUpstreamUnavailable, Message: textUnavailable}
}

func errorResult(toolError *ToolError) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: toolError.Error()}},
		IsError: true,
	}
}
