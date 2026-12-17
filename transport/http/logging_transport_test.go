package http

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/retail-ai-inc/bean/v2/config"
	bctx "github.com/retail-ai-inc/bean/v2/context"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type loggingRoundTripFunc func(*http.Request) (*http.Response, error)

func (f loggingRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type transportLogEntry struct {
	ctx    context.Context
	level  string
	fields map[string]any
	failed bool
}

type transportTestLogger struct {
	entries []transportLogEntry
}

func (l *transportTestLogger) TraceInfo(ctx context.Context, level string, fields map[string]any) {
	l.entries = append(l.entries, transportLogEntry{ctx: ctx, level: level, fields: fields})
}

func (l *transportTestLogger) TraceError(ctx context.Context, level string, fields map[string]any) {
	l.entries = append(l.entries, transportLogEntry{ctx: ctx, level: level, fields: fields, failed: true})
}

// Tests using this helper must remain serial because the constructor reads global config.
func loggingTestConfig(t *testing.T) *config.Config {
	t.Helper()
	original := config.Bean
	config.Bean = &config.Config{}
	t.Cleanup(func() { config.Bean = original })
	return config.Bean
}

func TestNewLoggingTransport(t *testing.T) {
	cfg := loggingTestConfig(t)
	cfg.AccessLog.ReqHeaderParam = []string{"X-Configured-Request"}
	cfg.AccessLog.ResHeaderParam = []string{"X-Configured-Response"}
	base := &http.Transport{}
	logger := &transportTestLogger{}

	for _, tt := range []struct {
		name string
		base http.RoundTripper
		opt  LoggingOptions
		want LoggingOptions
	}{
		{
			name: "defaults",
			want: LoggingOptions{
				BodyLimit: 64 * 1024, AllowedReqHeaders: cfg.AccessLog.ReqHeaderParam,
				AllowedRespHeaders: cfg.AccessLog.ResHeaderParam,
			},
		},
		{
			name: "explicit options", base: base,
			opt: LoggingOptions{
				DumpBody: true, BodyLimit: 12, LogType: "partner",
				AllowedReqHeaders: []string{"Accept"}, AllowedRespHeaders: []string{"Content-Type"},
			},
			want: LoggingOptions{
				DumpBody: true, BodyLimit: 12, LogType: "partner",
				AllowedReqHeaders: []string{"Accept"}, AllowedRespHeaders: []string{"Content-Type"},
			},
		},
		{
			name: "empty slices use config", base: base,
			opt: LoggingOptions{AllowedReqHeaders: []string{}, AllowedRespHeaders: []string{}},
			want: LoggingOptions{
				BodyLimit: 64 * 1024, AllowedReqHeaders: cfg.AccessLog.ReqHeaderParam,
				AllowedRespHeaders: cfg.AccessLog.ResHeaderParam,
			},
		},
		{
			name: "only request headers overridden", base: base,
			opt: LoggingOptions{AllowedReqHeaders: []string{"Accept"}},
			want: LoggingOptions{
				BodyLimit: 64 * 1024, AllowedReqHeaders: []string{"Accept"},
				AllowedRespHeaders: cfg.AccessLog.ResHeaderParam,
			},
		},
		{
			name: "only response headers overridden", base: base,
			opt: LoggingOptions{AllowedRespHeaders: []string{"Content-Type"}},
			want: LoggingOptions{
				BodyLimit: 64 * 1024, AllowedReqHeaders: cfg.AccessLog.ReqHeaderParam,
				AllowedRespHeaders: []string{"Content-Type"},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			transport, ok := NewLoggingTransport(tt.base, logger, tt.opt).(*LoggingTransport)
			require.True(t, ok)

			if tt.base == nil {
				assert.Same(t, http.DefaultTransport, transport.base)
			} else {
				assert.Same(t, base, transport.base)
			}

			assert.Same(t, logger, transport.logger)
			assert.Equal(t, tt.want, transport.opt)
		})
	}
}

func TestLoggingTransportRoundTripResults(t *testing.T) {
	loggingTestConfig(t)
	transportErr := errors.New("upstream unavailable")

	for _, tt := range []struct {
		name   string
		status int
		err    error
	}{
		{name: "success", status: http.StatusCreated},
		{name: "HTTP error status is still a successful round trip", status: http.StatusInternalServerError},
		{name: "transport error without response", err: transportErr},
		{name: "transport error with response", status: http.StatusBadGateway, err: transportErr},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, "https://example.com/path?q=value", nil)
			require.NoError(t, err)
			var response *http.Response

			if tt.status != 0 {
				response = &http.Response{StatusCode: tt.status}
			}

			logger := &transportTestLogger{}
			calls := 0
			base := loggingRoundTripFunc(func(got *http.Request) (*http.Response, error) {
				calls++
				assert.Same(t, req, got)
				assert.Empty(t, logger.entries, "log only after the round trip completes")
				return response, tt.err
			})

			got, gotErr := NewLoggingTransport(base, logger, LoggingOptions{}).RoundTrip(req)
			assert.Equal(t, 1, calls)
			assert.True(t, response == got, "return the original response, including nil")
			assert.True(t, tt.err == gotErr, "return the original error")
			require.Len(t, logger.entries, 1)
			entry := logger.entries[0]
			assert.Equal(t, req.Context(), entry.ctx)
			assert.Equal(t, "OUTBOUND_API", entry.level)
			assert.Equal(t, tt.err != nil, entry.failed)
			assert.Equal(t, http.MethodPost, entry.fields["method"])
			assert.Equal(t, req.URL.String(), entry.fields["url"])
			latency, ok := entry.fields["latency_ms"].(int64)
			require.True(t, ok)
			assert.GreaterOrEqual(t, latency, int64(0))

			if response != nil {
				assert.Equal(t, tt.status, entry.fields["status"])
			} else {
				assert.NotContains(t, entry.fields, "status")
			}

			if tt.err != nil {
				assert.Equal(t, tt.err.Error(), entry.fields["error"])
			} else {
				assert.NotContains(t, entry.fields, "error")
			}

			for _, field := range []string{"type", "id", "request_header", "response_header", "request_body", "response_body"} {
				assert.NotContains(t, entry.fields, field)
			}
		})
	}
}

func TestLoggingTransportRoundTripHeaders(t *testing.T) {
	cfg := loggingTestConfig(t)
	for _, fromConfig := range []bool{false, true} {
		name := "explicit headers"

		if fromConfig {
			name = "configured headers"
		}

		t.Run(name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, "https://example.com", nil)
			require.NoError(t, err)
			req = req.WithContext(bctx.SetRequestID(req.Context(), "request-123"))
			req.Header.Set("Accept", "application/json")
			req.Header.Set("X-Unselected", "not logged")
			response := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header)}
			response.Header.Add("Content-Type", "application/json")
			response.Header.Add("Content-Type", "text/plain")
			response.Header.Set("X-Unselected", "not logged")
			requestHeaders, responseHeaders := req.Header.Clone(), response.Header.Clone()
			opt := LoggingOptions{
				LogType:           "partner",
				AllowedReqHeaders: []string{"accept", "X-Missing"}, AllowedRespHeaders: []string{"content-type", "X-Missing"},
			}

			if fromConfig {
				cfg.AccessLog.ReqHeaderParam, cfg.AccessLog.ResHeaderParam = opt.AllowedReqHeaders, opt.AllowedRespHeaders
				opt.AllowedReqHeaders, opt.AllowedRespHeaders = nil, nil
			}

			logger := &transportTestLogger{}
			base := loggingRoundTripFunc(func(*http.Request) (*http.Response, error) { return response, nil })
			_, err = NewLoggingTransport(base, logger, opt).RoundTrip(req)
			require.NoError(t, err)
			require.Len(t, logger.entries, 1)
			fields := logger.entries[0].fields
			assert.Equal(t, "partner", fields["type"])
			assert.Equal(t, "request-123", fields["id"])
			assert.Equal(t, map[string]any{echo.HeaderXRequestID: "request-123", "accept": "application/json"}, fields["request_header"])
			assert.Equal(t, map[string]any{"content-type": "application/json"}, fields["response_header"])
			assert.Equal(t, requestHeaders, req.Header)
			assert.Equal(t, responseHeaders, response.Header)
		})
	}

	t.Run("context request ID without selected headers", func(t *testing.T) {
		cfg.AccessLog.ReqHeaderParam, cfg.AccessLog.ResHeaderParam = nil, nil
		req, err := http.NewRequest(http.MethodGet, "https://example.com", nil)
		require.NoError(t, err)
		req = req.WithContext(bctx.SetRequestID(req.Context(), "context-only"))
		logger := &transportTestLogger{}
		base := loggingRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK}, nil
		})
		_, err = NewLoggingTransport(base, logger, LoggingOptions{}).RoundTrip(req)
		require.NoError(t, err)
		require.Len(t, logger.entries, 1)
		assert.Equal(t, map[string]any{echo.HeaderXRequestID: "context-only"}, logger.entries[0].fields["request_header"])
		assert.NotContains(t, logger.entries[0].fields, "response_header")
	})
}

type transportCountingBody struct {
	io.Reader
	reads int
}

func (b *transportCountingBody) Read(p []byte) (int, error) {
	b.reads++
	return b.Reader.Read(p)
}

func (*transportCountingBody) Close() error { return nil }

func TestLoggingTransportRoundTripBodies(t *testing.T) {
	loggingTestConfig(t)
	for _, tt := range []struct {
		name         string
		dump         bool
		limit        int64
		requestBody  string
		responseBody string
		wantLogged   string
		nilBodies    bool
	}{
		{name: "disabled", requestBody: "request", responseBody: "response"},
		{name: "enabled", dump: true, requestBody: "request", responseBody: "response", wantLogged: "response"},
		{name: "empty bodies", dump: true},
		{name: "nil bodies", dump: true, nilBodies: true},
		{name: "response below limit", dump: true, limit: 20, requestBody: "request", responseBody: "response", wantLogged: "response"},
		{name: "response at limit", dump: true, limit: 8, requestBody: "request", responseBody: "response", wantLogged: "response"},
		{name: "response above limit", dump: true, limit: 3, requestBody: "untruncated request", responseBody: "response", wantLogged: "res"},
		{name: "default response limit", dump: true, responseBody: strings.Repeat("x", 64*1024+5), wantLogged: strings.Repeat("x", 64*1024)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, "https://example.com", nil)
			require.NoError(t, err)
			response := &http.Response{StatusCode: http.StatusOK}
			requestBody := &transportCountingBody{Reader: strings.NewReader(tt.requestBody)}
			responseBody := &transportCountingBody{Reader: strings.NewReader(tt.responseBody)}
			if !tt.nilBodies {
				req.Body, response.Body = requestBody, responseBody
			}
			base := loggingRoundTripFunc(func(got *http.Request) (*http.Response, error) {
				if !tt.nilBodies {
					if !tt.dump {
						assert.Zero(t, requestBody.reads, "disabled dumping must not consume the request")
						assert.Same(t, requestBody, got.Body)
					}
					body, readErr := io.ReadAll(got.Body)
					require.NoError(t, readErr)
					assert.Equal(t, tt.requestBody, string(body), "the base transport must receive the full request")
				}

				return response, nil
			})

			logger := &transportTestLogger{}
			got, err := NewLoggingTransport(base, logger, LoggingOptions{DumpBody: tt.dump, BodyLimit: tt.limit}).RoundTrip(req)
			require.NoError(t, err)
			require.Same(t, response, got)
			require.Len(t, logger.entries, 1)
			fields := logger.entries[0].fields

			if tt.dump && !tt.nilBodies {
				assert.Equal(t, tt.requestBody, fields["request_body"])
				assert.Equal(t, tt.wantLogged, fields["response_body"])
			} else {
				assert.NotContains(t, fields, "request_body")
				assert.NotContains(t, fields, "response_body")
			}

			if !tt.nilBodies {
				defer func() { assert.NoError(t, got.Body.Close()) }()
				defer func() { assert.NoError(t, req.Body.Close()) }()

				if !tt.dump {
					assert.Zero(t, responseBody.reads, "disabled dumping must not consume the response")
					assert.Same(t, responseBody, got.Body)
				}

				body, readErr := io.ReadAll(got.Body)
				require.NoError(t, readErr)
				assert.Equal(t, tt.responseBody, string(body), "the caller must receive the full response, including bytes beyond the log limit")
			}
		})
	}
}

type transportPartialErrorReader struct {
	data string
}

func (r *transportPartialErrorReader) Read(p []byte) (int, error) {
	if r.data == "" {
		return 0, io.EOF
	}

	n := copy(p, r.data)
	r.data = r.data[n:]

	return n, errors.New("body read failed")
}

func TestLoggingTransportRoundTripPartialBodyRead(t *testing.T) {
	loggingTestConfig(t)
	req, err := http.NewRequest(http.MethodPost, "https://example.com", nil)
	require.NoError(t, err)
	req.Body = io.NopCloser(&transportPartialErrorReader{data: "partial request"})
	response := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(&transportPartialErrorReader{data: "partial response"}),
	}

	base := loggingRoundTripFunc(func(got *http.Request) (*http.Response, error) {
		body, readErr := io.ReadAll(got.Body)
		require.NoError(t, readErr)
		assert.Equal(t, "partial request", string(body))
		return response, nil
	})

	logger := &transportTestLogger{}
	got, err := NewLoggingTransport(base, logger, LoggingOptions{DumpBody: true}).RoundTrip(req)
	require.NoError(t, err, "body dump read errors do not replace the base transport result")
	defer func() { assert.NoError(t, got.Body.Close()) }()
	defer func() { assert.NoError(t, req.Body.Close()) }()
	require.Len(t, logger.entries, 1)
	assert.False(t, logger.entries[0].failed)
	assert.Equal(t, "partial request", logger.entries[0].fields["request_body"])
	assert.Equal(t, "partial response", logger.entries[0].fields["response_body"])
	body, err := io.ReadAll(got.Body)
	require.NoError(t, err)
	assert.Equal(t, "partial response", string(body))
}
