package mcphttp

import (
	"net/http"
	"runtime/debug"

	"go.uber.org/zap"

	"github.com/geniusrabbit/blaze-api/mcp/requestctx"
)

// requestID reuses a valid inbound X-Request-ID or makes one, and echoes it.
func requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		id := request.Header.Get(requestctx.Header)
		if !requestctx.Valid(id) {
			id = requestctx.New()
		}
		writer.Header().Set(requestctx.Header, id)
		next.ServeHTTP(writer, request.WithContext(requestctx.WithRequestID(request.Context(), id)))
	})
}

// recoverPanic answers 500 to a panic in the HTTP layer or the verifier.
// It logs the panic type only: its value may hold request data.
func recoverPanic(logger *zap.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				if recovered == http.ErrAbortHandler {
					panic(recovered)
				}
				logger.Error("panic in HTTP handler",
					zap.String("request_id", requestctx.RequestID(request.Context())),
					zap.String("path", request.URL.Path),
					zap.String("stack", string(debug.Stack())))
				http.Error(writer, "internal error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(writer, request)
	})
}

// failureLog writes one line for every answer of 500 or more; successful
// requests have no access log (the tool-call line covers them).
func failureLog(logger *zap.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		recorder := &statusRecorder{ResponseWriter: writer, status: http.StatusOK}
		next.ServeHTTP(recorder, request)
		if recorder.status >= http.StatusInternalServerError {
			logger.Warn("HTTP request failed",
				zap.String("request_id", requestctx.RequestID(request.Context())),
				zap.String("path", request.URL.Path),
				zap.Int("status", recorder.status))
		}
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (recorder *statusRecorder) WriteHeader(status int) {
	recorder.status = status
	recorder.ResponseWriter.WriteHeader(status)
}

func (recorder *statusRecorder) Flush() {
	if flusher, ok := recorder.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (recorder *statusRecorder) Unwrap() http.ResponseWriter { return recorder.ResponseWriter }
