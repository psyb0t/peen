package server

import (
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/aichteeteapee"
	"github.com/psyb0t/aichteeteapee/serbewr/middleware"
	"github.com/psyb0t/ctxerrors"
	"github.com/psyb0t/ctxscope"
	"github.com/psyb0t/peen/internal/pkg/metrics"
	"github.com/psyb0t/peen/internal/pkg/openaicompat"
)

func normalizeRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provided := r.Header.Get(headerRequestID)
		if provided == "" {
			next.ServeHTTP(w, r)

			return
		}

		if _, err := uuid.Parse(provided); err == nil {
			next.ServeHTTP(w, r)

			return
		}

		request := r.Clone(r.Context())
		request.Header.Del(headerRequestID)
		next.ServeHTTP(w, request)
	})
}

func (s *Server) requestMetrics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startedAt := time.Now()

		s.deps.Metrics.HTTPStarted()

		writer := &metricsResponseWriter{
			BaseResponseWriter: middleware.BaseResponseWriter{
				ResponseWriter: w,
			},
			status: http.StatusOK,
		}
		next.ServeHTTP(writer, r)

		outcome := metrics.OutcomeSuccess
		if writer.status >= http.StatusInternalServerError {
			outcome = metrics.OutcomeError
		}

		s.deps.Metrics.HTTPCompleted(
			r.Method,
			metricRoute(r),
			strconv.Itoa(writer.status),
			outcome,
			time.Since(startedAt),
		)
	})
}

func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.deps.APIToken == "" {
			next.ServeHTTP(w, r)

			return
		}

		isBearerTokenValid := isValidBearerToken(
			r.Header.Get(headerAuthorization),
			s.deps.APIToken,
		)

		isWebSocketTokenValid := r.URL.Path == webSocketPath &&
			isValidWebSocketBearerToken(
				r.Header.Values(headerWebSocketProtocol),
				s.deps.APIToken,
			)
		if !isBearerTokenValid && !isWebSocketTokenValid {
			if r.URL.Path == openAIBaseURL ||
				strings.HasPrefix(r.URL.Path, openAIBaseURL+"/") {
				if err := openaicompat.WriteUnauthorized(w); err != nil {
					ctxscope.GetLogger(r.Context()).Debug(
						"OpenAI authentication response failed", "err", err)
				}

				return
			}

			writeAPIError(
				w,
				http.StatusUnauthorized,
				aichteeteapee.ErrorCodeUnauthorized,
				invalidBearerTokenMessage,
			)

			return
		}

		next.ServeHTTP(w, r)
	})
}

func isValidWebSocketBearerToken(
	protocolHeaders []string,
	expectedToken string,
) bool {
	for _, header := range protocolHeaders {
		for protocol := range strings.SplitSeq(header, ",") {
			encodedToken, found := strings.CutPrefix(
				strings.TrimSpace(protocol),
				webSocketBearerSubprotocolPrefix,
			)
			if !found {
				continue
			}

			token, err := base64.RawURLEncoding.DecodeString(encodedToken)
			if err != nil {
				continue
			}

			if subtle.ConstantTimeCompare(token, []byte(expectedToken)) == 1 {
				return true
			}
		}
	}

	return false
}

func isValidBearerToken(authorization string, expectedToken string) bool {
	scheme, token, found := strings.Cut(authorization, " ")
	if !found || !strings.EqualFold(scheme, bearerScheme) {
		return false
	}

	return subtle.ConstantTimeCompare(
		[]byte(token),
		[]byte(expectedToken),
	) == 1
}

func (s *Server) limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit := maximumRequestBodyBytes

		if r.Method == http.MethodPut &&
			r.URL.Path == workspaceFileContentPath {
			maximum := s.deps.MaxFileAPIBytes
			if maximum <= 0 {
				maximum = defaultMaxFileAPIBytes
			}

			limit = int64(base64.StdEncoding.EncodedLen(int(maximum))) +
				fileRequestBodyOverhead
		}

		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next.ServeHTTP(w, r)
	})
}

// validateJSONBody rejects malformed or concatenated JSON values before the
// generated binder reads the request. encoding/json accepts a valid first
// value by default, which would otherwise let a second request body through.
func validateJSONBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hasJSONRequestBody(r) {
			next.ServeHTTP(w, r)

			return
		}

		originalBody := r.Body

		body, readErr := io.ReadAll(originalBody)
		if closeErr := originalBody.Close(); closeErr != nil {
			ctxscope.GetLogger(r.Context()).Warn(
				"closing HTTP request body failed",
				"err", closeErr,
			)
		}

		if readErr != nil {
			ctxscope.GetLogger(r.Context()).Warn(
				"reading HTTP JSON body failed",
				"err", readErr,
			)
			writeAPIError(
				w,
				http.StatusBadRequest,
				aichteeteapee.ErrorCodeValidationFailed,
				invalidJSONBodyMessage,
			)

			return
		}

		r.Body = io.NopCloser(bytes.NewReader(body))
		if isSingleJSONValue(body) {
			next.ServeHTTP(w, r)

			return
		}

		ctxscope.GetLogger(r.Context()).Debug("HTTP JSON body rejected")
		writeAPIError(
			w,
			http.StatusBadRequest,
			aichteeteapee.ErrorCodeValidationFailed,
			invalidJSONBodyMessage,
		)
	})
}

func hasJSONRequestBody(r *http.Request) bool {
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
		mediaType, _, _ := strings.Cut(
			r.Header.Get(headerContentType),
			";",
		)

		return strings.EqualFold(strings.TrimSpace(mediaType), mediaTypeJSON)
	default:
		return false
	}
}

func isSingleJSONValue(body []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))

	value := json.RawMessage{}
	if err := decoder.Decode(&value); err != nil {
		return false
	}

	return errors.Is(decoder.Decode(&value), io.EOF)
}

func negotiateResponse(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !acceptedRepresentation(r.Header.Get(headerAccept)) {
			writeAPIError(
				w,
				http.StatusNotAcceptable,
				aichteeteapee.ErrorCodeBadRequest,
				unsupportedResponseMessage,
			)

			return
		}

		next.ServeHTTP(w, r)
	})
}

func acceptedRepresentation(accept string) bool {
	if accept == "" {
		return true
	}

	for value := range strings.SplitSeq(accept, ",") {
		mediaType, _, _ := strings.Cut(strings.TrimSpace(value), ";")
		switch mediaType {
		case mediaTypeAny, mediaTypeJSON:
			return true
		}
	}

	return false
}

type metricsResponseWriter struct {
	middleware.BaseResponseWriter
	status      int
	wroteHeader bool
}

func (w *metricsResponseWriter) WriteHeader(status int) {
	if w.wroteHeader {
		return
	}

	w.status = status
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *metricsResponseWriter) Write(body []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}

	written, err := w.ResponseWriter.Write(body)
	if err != nil {
		return written, ctxerrors.Wrap(err, "write HTTP response")
	}

	return written, nil
}

// metricRoute names the route a request is counted under. The label set is
// bounded: the two probes, the WebSocket, the two protocol mounts, the
// control surface, and the path templates of the OpenAPI spec. A REST path
// the spec does not declare is "unmatched", so a client cannot create new
// series by inventing paths.
func metricRoute(r *http.Request) string {
	path := r.URL.Path

	switch {
	case path == healthzPath, path == readyPath, path == webSocketPath:
		return path
	case path == mcpBaseURL || strings.HasPrefix(path, mcpBaseURL+"/"):
		return mcpBaseURL
	case path == openAIBaseURL || strings.HasPrefix(path, openAIBaseURL+"/"):
		return openAIBaseURL
	case path == apiBaseURL || strings.HasPrefix(path, apiBaseURL+"/"):
		return apiMetricRoute(r)
	default:
		return metricRouteControlSurface
	}
}

// apiMetricRoute is the spec's path template for a REST request, such as
// "/api/v1/session/jobs/{jobId}/output".
func apiMetricRoute(r *http.Request) string {
	router, err := specRouter()
	if err != nil {
		return metricRouteUnmatched
	}

	route, _, err := router.FindRoute(r)
	if err != nil {
		return metricRouteUnmatched
	}

	return apiBaseURL + route.Path
}
