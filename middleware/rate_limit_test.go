// MIT License

// Copyright (c) The RAI Authors

// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:

// The above copyright notice and this permission notice shall be included in all
// copies or substantial portions of the Software.

// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
// SOFTWARE.

package middleware

import (
	"context"
	"errors"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/retail-ai-inc/limiter/discovery"

	"github.com/labstack/echo/v5"
	"github.com/retail-ai-inc/limiter/client"
	"github.com/retail-ai-inc/limiter/protocol"
)

type fakeAdmitter struct {
	calls    int
	id       string
	decision client.Decision
	err      error
}

func (f *fakeAdmitter) Allow(_ context.Context, id string) (client.Decision, error) {
	f.calls++
	f.id = id
	return f.decision, f.err
}

func (*fakeAdmitter) Close() error { return nil }

// Compose the same public binding and route adapter used by Bean, with a fake SDK.
type testRateLimitConfig struct {
	Client       rateLimitClient
	KeyExtractor func(*echo.Context) (string, error)
	Skipper      func(*echo.Context) bool
}

func testRateLimitWithConfig(cfg testRateLimitConfig) (echo.MiddlewareFunc, error) {
	m, err := RateLimiterWithConfig(RateLimiterConfig{Skipper: cfg.Skipper, KeyExtractor: cfg.KeyExtractor})
	if err != nil {
		return nil, err
	}
	owner := &RateLimiter{client: cfg.Client}
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return owner.Bind(m(next))
	}, nil
}

func TestRateLimitAdapter(t *testing.T) {
	for _, tc := range []struct {
		name    string
		allowed bool
		err     error
		retry   int64
		status  int
	}{
		{"allow", true, nil, 0, 204},
		{"deny", false, nil, 10, 429},
		{"unavailable", false, errors.New("capacity exhausted"), 0, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeAdmitter{decision: client.Decision{Decision: protocol.Decision{Allowed: tc.allowed, RetryAfterMs: tc.retry}, Source: client.Remote}, err: tc.err}
			m, err := testRateLimitWithConfig(testRateLimitConfig{Client: f, KeyExtractor: func(c *echo.Context) (string, error) { return c.Get("tenant").(string), nil }})
			if err != nil {
				t.Fatal(err)
			}

			e := echo.New()
			e.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
				return func(c *echo.Context) error { c.Set("tenant", "canonical-tenant"); return next(c) }
			})

			e.Use(m)
			e.GET("/", func(c *echo.Context) error { return c.NoContent(204) })

			w := httptest.NewRecorder()
			e.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))

			if w.Code != tc.status || f.id != "canonical-tenant" || f.calls != 1 {
				t.Fatalf("%d %s %+v", w.Code, w.Body.String(), f)
			}

			if tc.status == 429 && w.Header().Get("Retry-After") != "1" {
				t.Fatal("Retry-After did not round up")
			}
		})
	}
}

func TestRateLimitSkipsAndIdentityErrors(t *testing.T) {
	f := &fakeAdmitter{}
	m, _ := testRateLimitWithConfig(testRateLimitConfig{Client: f, Skipper: func(c *echo.Context) bool { return c.Path() == "/healthz" }, KeyExtractor: func(*echo.Context) (string, error) { return "", echo.NewHTTPError(401, "unauthenticated") }})
	e := echo.New()
	e.Use(m)
	e.GET("/healthz", func(c *echo.Context) error { return c.NoContent(204) })
	e.GET("/", func(c *echo.Context) error { return c.NoContent(204) })

	for path, want := range map[string]int{"/healthz": 204, "/": 401} {
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want {
			t.Fatal(w.Code)
		}
	}

	if f.calls != 0 {
		t.Fatal("identity error or skipped route consumed quota")
	}

	if _, err := testRateLimitWithConfig(testRateLimitConfig{}); err == nil {
		t.Fatal("accepted missing dependencies")
	}
}

func BenchmarkRateLimitMiddleware(b *testing.B) {
	m, _ := testRateLimitWithConfig(testRateLimitConfig{Client: &benchmarkAdmitter{}, KeyExtractor: func(*echo.Context) (string, error) { return "tenant", nil }})
	e := echo.New()
	handler := m(func(c *echo.Context) error { return c.NoContent(http.StatusNoContent) })
	req := httptest.NewRequest("GET", "/", nil)

	b.ReportAllocs()
	for b.Loop() {
		c := e.NewContext(req, httptest.NewRecorder())

		if err := handler(c); err != nil {
			b.Fatal(err)
		}
	}
}

type benchmarkAdmitter struct{}

func (*benchmarkAdmitter) Close() error { return nil }

func (*benchmarkAdmitter) Allow(context.Context, string) (client.Decision, error) {
	return client.Decision{Decision: protocol.Decision{Allowed: true}, Source: client.Remote}, nil
}

func TestRateLimitRetryAfterBounds(t *testing.T) {
	for _, tc := range []struct {
		retry int64
		want  string
	}{{999, "1"}, {1000, "1"}, {1001, "2"}, {math.MaxInt64, "9223372036854776"}} {
		f := &fakeAdmitter{decision: client.Decision{Decision: protocol.Decision{ClientID: "a", RetryAfterMs: tc.retry}, Source: client.LocalFallback}}
		m, err := testRateLimitWithConfig(testRateLimitConfig{Client: f, KeyExtractor: func(*echo.Context) (string, error) { return "a", nil }})
		if err != nil {
			t.Fatal(err)
		}
		e := echo.New()
		e.Use(m)
		e.GET("/", func(c *echo.Context) error { t.Error("denial reached handler"); return nil })
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != 429 || w.Header().Get("Retry-After") != tc.want {
			t.Fatalf("retry %d: status %d, header %q", tc.retry, w.Code, w.Header().Get("Retry-After"))
		}
	}
}

func TestRateLimitStoresFullDecision(t *testing.T) {
	for _, tc := range []struct {
		name     string
		decision client.Decision
		err      error
		status   int
		present  bool
	}{
		{"allowed", client.Decision{Decision: protocol.Decision{ClientID: "a", Allowed: true, Remaining: 7}, Source: client.Remote}, nil, 204, true},
		{"denied", client.Decision{Decision: protocol.Decision{ClientID: "a", Remaining: 0, RetryAfterMs: 550}, Source: client.LocalFallback}, nil, 429, true},
		{"sdk-error", client.Decision{}, errors.New("unavailable"), 503, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeAdmitter{decision: tc.decision, err: tc.err}
			m, err := testRateLimitWithConfig(testRateLimitConfig{Client: f, KeyExtractor: func(*echo.Context) (string, error) { return "a", nil }})
			if err != nil {
				t.Fatal(err)
			}
			e := echo.New()
			c := e.NewContext(httptest.NewRequest("GET", "/", nil), httptest.NewRecorder())
			calls := 0
			err = m(func(c *echo.Context) error {
				calls++
				d, ok := c.Get(rateLimitDecisionContextKey).(client.Decision)
				if !ok || d != tc.decision {
					t.Fatalf("handler received %v, want %v", d, tc.decision)
				}
				return c.NoContent(204)
			})(c)
			if err != nil {
				e.HTTPErrorHandler(c, err)
			}
			d, ok := c.Get(rateLimitDecisionContextKey).(client.Decision)
			if ok != tc.present || (ok && d != tc.decision) {
				t.Fatal("wrong error-handler decision", d, ok)
			}
			resp, _ := echo.UnwrapResponse(c.Response())
			if resp == nil || resp.Status != tc.status {
				t.Fatalf("status %v, want %d", resp, tc.status)
			}
			wantCalls := 0
			if tc.decision.Allowed {
				wantCalls = 1
			}
			if f.calls != 1 || calls != wantCalls {
				t.Fatal("quota checked twice or denied handler executed", f.calls, calls)
			}
			if ok && c.Get("bean.rateLimit.source") != tc.decision.Source {
				t.Fatal("source metadata changed")
			}
		})
	}
}

// Exercise the real SDK binary transport through Bean's middleware and lifecycle.
func TestRateLimitTCPBinarySDK(t *testing.T) {
	cfg := client.Config{On: true, Rate: 100, Burst: 1, Discovery: discovery.Config{Type: "static", Timeout: "1s", Targets: []string{"tcp://limiter.test:9090"}}}
	cfg.LocalFallback.MaxPossibleReplicas = 20
	var checks atomic.Int64
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || address != "limiter.test:9090" {
			t.Errorf("wrong transport %s %s", network, address)
		}
		caller, peer := net.Pipe()
		go func() {
			defer func() { _ = peer.Close() }()
			for {
				f, err := protocol.ReadFrame(peer)
				if err != nil {
					return
				}
				if f.Operation != protocol.OpCheck {
					t.Errorf("unexpected operation %x", f.Operation)
					return
				}
				req, err := protocol.DecodeChecks(f.Payload)
				if err != nil {
					t.Error(err)
					return
				}
				ds := make([]protocol.Decision, len(req.Checks))
				for i, c := range req.Checks {
					if c.ClientID != "acme" {
						t.Errorf("wrong identity %s", c.ClientID)
					}
					allowed := checks.Add(1) == 1
					ds[i] = protocol.Decision{ClientID: c.ClientID, Allowed: allowed}
					if !allowed {
						ds[i].RetryAfterMs = 50
					}
				}
				// Respond beyond the old 5ms default to exercise the configured budget.
				time.Sleep(20 * time.Millisecond)
				body, err := protocol.EncodeDecisions(ds)
				if err != nil {
					t.Error(err)
					return
				}
				if protocol.WriteFrame(peer, protocol.OpCheckReply, body) != nil {
					return
				}
			}
		}()
		return caller, nil
	}
	sdk, err := client.New(cfg, client.WithDialContext(dial))
	if err != nil {
		t.Fatal(err)
	}
	e := echo.New()
	manager := &RateLimiter{client: sdk}
	t.Cleanup(func() { _ = manager.Close() })
	limit, err := RateLimiterWithConfig(RateLimiterConfig{KeyExtractor: func(*echo.Context) (string, error) { return "acme", nil }})
	if err != nil {
		t.Fatal(err)
	}
	e.Use(manager.Bind, limit)
	e.GET("/", func(c *echo.Context) error {
		d, ok := RateLimitDecision(c)
		if !ok || d.ClientID != "acme" || !d.Allowed || d.Remaining != 0 || d.RetryAfterMs != 0 || d.Source != client.Remote {
			t.Error("missing admitted decision", d, ok)
		}
		return c.NoContent(204)
	})
	defaultErrorHandler := e.HTTPErrorHandler
	var deniedDecision bool
	e.HTTPErrorHandler = func(c *echo.Context, err error) {
		d, ok := RateLimitDecision(c)
		if !ok || d.Allowed || d.RetryAfterMs != 50 || d.Source != client.Remote {
			t.Error("missing denied decision", d, ok)
		}
		deniedDecision = ok
		defaultErrorHandler(c, err)
	}
	for _, want := range []int{204, 429} {
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != want {
			t.Fatalf("response %d, want %d: %s", w.Code, want, w.Body.String())
		}
		if want == 429 && w.Header().Get("Retry-After") != "1" {
			t.Fatal("missing retry delay", w.Header())
		}
	}
	if !deniedDecision {
		t.Fatal("denied decision was unavailable to the error handler")
	}
	stats := sdk.Stats()
	if stats.RemoteDecisions != 2 || stats.RemoteDenied != 1 || stats.LocalDecisions != 0 || stats.Errors != 0 {
		t.Fatalf("wrong SDK accounting: %+v", stats)
	}
}

func rateLimiterTestConfig() client.Config {
	cfg := client.Config{On: true, Rate: 100, Burst: 20, Discovery: discovery.Config{Type: "static", Targets: []string{"127.0.0.1:9090"}}}
	cfg.LocalFallback.MaxPossibleReplicas = 20
	return cfg
}

func TestRateLimiterInitializationAndBinding(t *testing.T) {
	disabled, err := NewRateLimiter(client.Config{})
	if err != nil || disabled.client != nil {
		t.Fatal("disabled configuration created an SDK", disabled, err)
	}
	if _, err := NewRateLimiter(client.Config{On: true}); err == nil {
		t.Fatal("accepted invalid enabled configuration")
	}
	invalid := rateLimiterTestConfig()
	invalid.Discovery.Timeout = "not-a-duration"
	if _, err := NewRateLimiter(invalid); err == nil {
		t.Fatal("accepted invalid enabled discovery.timeout")
	}
	for _, cfg := range []RateLimiterConfig{
		{},
		{Skipper: func(*echo.Context) bool { return true }},
	} {
		if _, err := RateLimiterWithConfig(cfg); err == nil {
			t.Fatal("accepted a missing identity extractor")
		}
	}
	limit, err := RateLimiterWithConfig(RateLimiterConfig{KeyExtractor: func(*echo.Context) (string, error) {
		t.Error("missing or disabled binding invoked the extractor")
		return "tenant", nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, bound := range []bool{false, true} {
		e := echo.New()
		if bound {
			e.Use(disabled.Bind)
		}
		e.Use(limit)
		e.GET("/", func(c *echo.Context) error { return c.NoContent(204) })
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		want := 503
		if bound {
			want = 204
		}
		if w.Code != want {
			t.Fatalf("bound=%v: status=%d, want=%d", bound, w.Code, want)
		}
	}
}

func TestRateLimiterBindingsAreIsolated(t *testing.T) {
	limit, err := RateLimiterWithConfig(RateLimiterConfig{KeyExtractor: func(*echo.Context) (string, error) { return "tenant", nil }})
	if err != nil {
		t.Fatal(err)
	}
	allowed := &fakeAdmitter{decision: client.Decision{Decision: protocol.Decision{Allowed: true, Remaining: 7}, Source: client.Remote}}
	denied := &fakeAdmitter{decision: client.Decision{Decision: protocol.Decision{RetryAfterMs: 50}, Source: client.Remote}}
	first, second := echo.New(), echo.New()
	first.Use((&RateLimiter{client: allowed}).Bind, limit)
	second.Use((&RateLimiter{client: denied}).Bind, limit)
	for _, e := range []*echo.Echo{first, second} {
		e.GET("/", func(c *echo.Context) error { return c.NoContent(204) })
	}
	for _, tc := range []struct {
		e      *echo.Echo
		status int
	}{{first, 204}, {second, 429}, {first, 204}} {
		w := httptest.NewRecorder()
		tc.e.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		if w.Code != tc.status {
			t.Fatalf("status=%d, want=%d", w.Code, tc.status)
		}
	}
	if allowed.calls != 2 || denied.calls != 1 {
		t.Fatal("requests used another application's client", allowed.calls, denied.calls)
	}
}

func assertRateLimiterClosed(t *testing.T, manager *RateLimiter, limit echo.MiddlewareFunc) {
	t.Helper()
	e := echo.New()
	c := e.NewContext(httptest.NewRequest("GET", "/", nil), httptest.NewRecorder())
	err := manager.Bind(limit(func(*echo.Context) error { t.Error("closed SDK admitted request"); return nil }))(c)
	var he *echo.HTTPError
	if !errors.As(err, &he) || he.Code != 503 || !errors.Is(err, client.ErrClosed) {
		t.Fatal("SDK survived close", err)
	}
}

func TestRateLimiterSharesAndClosesSDK(t *testing.T) {
	manager, err := NewRateLimiter(rateLimiterTestConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	first := manager.client
	extract := func(*echo.Context) (string, error) { return "tenant", nil }
	for range 2 {
		if _, err := RateLimiterWithConfig(RateLimiterConfig{KeyExtractor: extract}); err != nil {
			t.Fatal(err)
		}
		if manager.client != first {
			t.Fatal("route registration replaced the shared SDK")
		}
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	// Registration cannot reopen a client; even a new adapter uses the closed SDK.
	limit, err := RateLimiterWithConfig(RateLimiterConfig{KeyExtractor: extract})
	if err != nil {
		t.Fatal(err)
	}
	assertRateLimiterClosed(t, manager, limit)
}

func TestRateLimiterConcurrentRegistrationAndClose(t *testing.T) {
	manager, err := NewRateLimiter(rateLimiterTestConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	first := manager.client
	extract := func(*echo.Context) (string, error) { return "tenant", nil }
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if i%2 == 0 {
				if err := manager.Close(); err != nil {
					t.Error(err)
				}
			} else if _, err := RateLimiterWithConfig(RateLimiterConfig{KeyExtractor: extract}); err != nil {
				t.Error(err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if manager.client != first {
		t.Fatal("concurrent registration replaced the shared SDK")
	}
	limit, err := RateLimiterWithConfig(RateLimiterConfig{KeyExtractor: extract})
	if err != nil {
		t.Fatal(err)
	}
	assertRateLimiterClosed(t, manager, limit)
}
