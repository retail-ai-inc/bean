package http

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/retail-ai-inc/bean/v3/config"
	bctx "github.com/retail-ai-inc/bean/v3/context"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeLogger struct {
	mu     sync.Mutex
	fields []map[string]any
}

func (l *fakeLogger) TraceInfo(_ context.Context, _ string, fields map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fields = append(l.fields, fields)
}

func (l *fakeLogger) TraceError(ctx context.Context, level string, fields map[string]any) {
	l.TraceInfo(ctx, level, fields)
}

type trackingBody struct {
	io.Reader
	closed bool
}

func (b *trackingBody) Close() error { b.closed = true; return nil }

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLoggingTransport_ResponseBodyCloseReachesOriginal(t *testing.T) {
	body := &trackingBody{Reader: strings.NewReader("0123456789")}
	base := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: body}, nil
	})
	logger := &fakeLogger{}
	rt := NewLoggingTransport(base, logger, LoggingOptions{DumpBody: true, BodyLimit: 4})

	req, err := http.NewRequest(http.MethodGet, "http://example.test/", nil)
	require.NoError(t, err)
	resp, err := rt.RoundTrip(req)
	require.NoError(t, err)

	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "0123456789", string(got))
	require.NoError(t, resp.Body.Close())
	assert.True(t, body.closed, "closing the response body must close the original body")
	assert.Equal(t, "0123", logger.fields[0]["response_body"])
}

func TestLoggingTransport_SwitchingProtocolsBodyNotWrapped(t *testing.T) {
	body := &trackingBody{Reader: strings.NewReader("")}
	base := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusSwitchingProtocols, Header: http.Header{}, Body: body}, nil
	})
	rt := NewLoggingTransport(base, &fakeLogger{}, LoggingOptions{DumpBody: true})

	req, err := http.NewRequest(http.MethodGet, "http://example.test/", nil)
	require.NoError(t, err)
	resp, err := rt.RoundTrip(req)
	require.NoError(t, err)
	assert.Same(t, body, resp.Body)
}

func TestLoggingTransport_RequestBody(t *testing.T) {
	const payload = "request-payload-longer-than-limit"

	for name, newBody := range map[string]func() io.Reader{
		// http.NewRequest sets GetBody for a strings.Reader: the prefix is read from a copy.
		"with GetBody": func() io.Reader { return strings.NewReader(payload) },
		// No GetBody: the prefix is read from the body and replayed.
		"without GetBody": func() io.Reader { return io.MultiReader(strings.NewReader(payload)) },
	} {
		t.Run(name, func(t *testing.T) {
			var sent string
			base := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				b, err := io.ReadAll(r.Body)
				sent = string(b)
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}, err
			})
			logger := &fakeLogger{}
			rt := NewLoggingTransport(base, logger, LoggingOptions{DumpBody: true, BodyLimit: 7})

			req, err := http.NewRequest(http.MethodPost, "http://example.test/", newBody())
			require.NoError(t, err)
			_, err = rt.RoundTrip(req)
			require.NoError(t, err)

			assert.Equal(t, payload, sent, "the whole body must be sent")
			assert.Equal(t, payload[:7], logger.fields[0]["request_body"])
		})
	}
}

type failingBody struct {
	closed bool
}

func (b *failingBody) Read([]byte) (int, error) { return 0, errors.New("disk error") }
func (b *failingBody) Close() error             { b.closed = true; return nil }

// A request body read error must fail the request instead of sending a truncated body.
func TestLoggingTransport_RequestBodyReadError(t *testing.T) {
	called := false
	base := roundTripFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}, nil
	})
	rt := NewLoggingTransport(base, &fakeLogger{}, LoggingOptions{DumpBody: true})

	body := &failingBody{}
	req, err := http.NewRequest(http.MethodPost, "http://example.test/", body)
	require.NoError(t, err)
	_, err = rt.RoundTrip(req)
	assert.EqualError(t, err, "disk error")
	assert.False(t, called)
	assert.True(t, body.closed)
}

// A streaming response (SSE, long polling) must be returned to the caller without waiting for its body; it is
// logged once read to the end or closed.
func TestLoggingTransport_StreamingResponseIsNotBlocked(t *testing.T) {
	pr, pw := io.Pipe()
	base := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr}, nil
	})
	logger := &fakeLogger{}
	rt := NewLoggingTransport(base, logger, LoggingOptions{DumpBody: true, BodyLimit: 1024})

	req, err := http.NewRequest(http.MethodGet, "http://example.test/events", nil)
	require.NoError(t, err)

	type result struct {
		resp *http.Response
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := rt.RoundTrip(req)
		done <- result{resp, err}
	}()

	var resp *http.Response
	select {
	case r := <-done:
		require.NoError(t, r.err)
		resp = r.resp
	case <-time.After(time.Second):
		t.Fatal("RoundTrip blocked on the response body")
	}

	go func() { _, _ = pw.Write([]byte("data: 1\n\n")) }()
	buf := make([]byte, 64)
	n, err := resp.Body.Read(buf)
	require.NoError(t, err)
	assert.Equal(t, "data: 1\n\n", string(buf[:n]))

	logger.mu.Lock()
	assert.Empty(t, logger.fields, "logged when the body ends or is closed")
	logger.mu.Unlock()

	require.NoError(t, resp.Body.Close())
	logger.mu.Lock()
	defer logger.mu.Unlock()
	require.Len(t, logger.fields, 1)
	assert.Equal(t, "data: 1\n\n", logger.fields[0]["response_body"])
}

// Credentials are not logged in clear text, even when their header is in the allowed headers.
func TestLoggingTransport_RedactsSensitiveHeaders(t *testing.T) {
	base := roundTripFunc(func(*http.Request) (*http.Response, error) {
		h := http.Header{}
		h.Set("Set-Cookie", "session=s3cr3t")
		h.Set("Content-Type", "application/json")
		return &http.Response{StatusCode: http.StatusOK, Header: h, Body: http.NoBody}, nil
	})
	logger := &fakeLogger{}
	rt := NewLoggingTransport(base, logger, LoggingOptions{
		AllowedReqHeaders:  []string{"Authorization", "X-Api-Key", "X-Auth-Token", "User-Agent"},
		AllowedRespHeaders: []string{"Set-Cookie", "Content-Type"},
	})

	req, err := http.NewRequest(http.MethodGet, "http://example.test/", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("X-Api-Key", "k")
	req.Header.Set("X-Auth-Token", "t")
	req.Header.Set("User-Agent", "bean")
	_, err = rt.RoundTrip(req)
	require.NoError(t, err)

	reqHeader := logger.fields[0]["request_header"].(map[string]any)
	assert.Equal(t, "[REDACTED]", reqHeader["Authorization"])
	assert.Equal(t, "[REDACTED]", reqHeader["X-Api-Key"])
	assert.Equal(t, "[REDACTED]", reqHeader["X-Auth-Token"])
	assert.Equal(t, "bean", reqHeader["User-Agent"])

	respHeader := logger.fields[0]["response_header"].(map[string]any)
	assert.Equal(t, "[REDACTED]", respHeader["Set-Cookie"])
	assert.Equal(t, "application/json", respHeader["Content-Type"])
}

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

			if !tt.nilBodies {
				if !tt.dump {
					assert.Zero(t, responseBody.reads, "disabled dumping must not consume the response")
					assert.Same(t, responseBody, got.Body)
				}

				// The response body is logged as the caller reads it, once it ends or is closed.
				body, readErr := io.ReadAll(got.Body)
				require.NoError(t, readErr)
				assert.Equal(t, tt.responseBody, string(body), "the caller must receive the full response, including bytes beyond the log limit")
				require.NoError(t, got.Body.Close())
				require.NoError(t, req.Body.Close())
			}

			require.Len(t, logger.entries, 1)
			fields := logger.entries[0].fields

			if tt.dump && !tt.nilBodies {
				wantRequest := tt.requestBody
				if tt.limit > 0 && int64(len(wantRequest)) > tt.limit {
					wantRequest = wantRequest[:tt.limit]
				}
				assert.Equal(t, wantRequest, fields["request_body"])
				assert.Equal(t, tt.wantLogged, fields["response_body"])
			} else {
				assert.NotContains(t, fields, "request_body")
				assert.NotContains(t, fields, "response_body")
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

// A response body read error is logged with the bytes read so far; the caller still gets the original error.
func TestLoggingTransport_ResponseBodyReadError(t *testing.T) {
	loggingTestConfig(t)
	req, err := http.NewRequest(http.MethodPost, "https://example.com", nil)
	require.NoError(t, err)
	response := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(&transportPartialErrorReader{data: "partial response"}),
	}
	base := loggingRoundTripFunc(func(*http.Request) (*http.Response, error) { return response, nil })

	logger := &transportTestLogger{}
	got, err := NewLoggingTransport(base, logger, LoggingOptions{DumpBody: true}).RoundTrip(req)
	require.NoError(t, err)
	defer func() { assert.NoError(t, got.Body.Close()) }()
	body, readErr := io.ReadAll(got.Body)
	assert.EqualError(t, readErr, "body read failed")
	assert.Equal(t, "partial response", string(body))
	require.Len(t, logger.entries, 1)
	assert.False(t, logger.entries[0].failed)
	assert.Equal(t, "partial response", logger.entries[0].fields["response_body"])
	assert.Equal(t, "body read failed", logger.entries[0].fields["response_body_error"])
}
