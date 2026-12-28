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

package bean

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/labstack/echo/v5"
	"github.com/retail-ai-inc/bean/v3/config"
	berror "github.com/retail-ai-inc/bean/v3/error"
	"github.com/retail-ai-inc/bean/v3/middleware"
	"github.com/retail-ai-inc/limiter/client"
	"github.com/retail-ai-inc/limiter/discovery"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
)

func TestBean_UseErrorHandlerFuncs(t *testing.T) {
	b := &Bean{}
	assert.Empty(t, b.errorHandlerFuncs)

	b.UseErrorHandlerFuncs(func(err error, c *echo.Context) (bool, error) {
		return true, nil
	})
	assert.Equal(t, 1, len(b.errorHandlerFuncs))
}

func TestDefaultHTTPErrorHandler(t *testing.T) {
	b := &Bean{}
	b.Echo = echo.New()

	b.UseErrorHandlerFuncs(
		func(err error, c *echo.Context) (bool, error) {
			he, ok := err.(*fakeError)
			if !ok {
				return false, nil
			}
			err = c.JSON(http.StatusBadRequest, map[string]interface{}{
				"errorCode": "fake code",
				"errors":    he.Error(),
			})
			return ok, err
		},
		func(_ error, c *echo.Context) (bool, error) {
			err := c.JSON(http.StatusInternalServerError, map[string]interface{}{
				"errorCode": "default code",
				"errors":    "default catched!",
			})
			return true, err
		},
	)

	b.Echo.HTTPErrorHandler = b.DefaultHTTPErrorHandler()

	b.Echo.Any("/fake", func(c *echo.Context) error {
		return newFakeError("fake error")
	})
	b.Echo.Any("/default", func(c *echo.Context) error {
		return echo.NewHTTPError(http.StatusInternalServerError, "default error")
	})

	// With Debug=true plain response contains error message
	code, body := request(http.MethodGet, "/fake", b.Echo)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, `{"errorCode":"fake code","errors":"fake error"}`+"\n", body)
	// and special handling for HTTPError
	code, body = request(http.MethodGet, "/default", b.Echo)
	assert.Equal(t, http.StatusInternalServerError, code)
	assert.Equal(t, `{"errorCode":"default code","errors":"default catched!"}`+"\n", body)
}

func request(method, path string, e *echo.Echo) (int, string) {
	req := httptest.NewRequest(method, path, nil)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

type fakeError struct {
	Message string
}

func (f *fakeError) Error() string {
	return f.Message
}

func newFakeError(msg string) error {
	return &fakeError{
		Message: msg,
	}
}

func TestBean_ServeAt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping TestBean_ServeAt on Windows: process signaling is not supported")
	}
	type fields struct {
		sdTimeout time.Duration
	}
	tests := []struct {
		name        string
		fields      fields
		wantErr     bool
		wantLongSdn bool
		wantConnErr bool
		wantSuccess bool
		_           struct{}
	}{
		{
			name: "graceful shutdown success",
			fields: fields{
				sdTimeout: 0, // timeout will be 30s by default
			},
			wantErr:     false,
			wantLongSdn: true,
			wantConnErr: false,
			wantSuccess: true,
		},
		{
			name: "graceful shutdown timeout",
			fields: fields{
				sdTimeout: 1 * time.Second, // Ensure timeout is less than sleep duration
			},
			wantErr:     true,
			wantLongSdn: false,
			wantConnErr: false,
			wantSuccess: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := &Bean{
				Echo:     echo.New(),
				Config:   config.Config{},
				Validate: validator.New(),
			}
			b.Config.HTTP.ShutdownTimeout = tt.fields.sdTimeout

			sleepDur := 3 * time.Second
			b.Echo.GET("/fake", func(c *echo.Context) error {
				ctx := c.Request().Context()
				t.Logf("Sleeping for %v\n", sleepDur)
				select {
				case <-time.After(sleepDur):
					t.Logf("Completed sleeping for %v\n", sleepDur)
					return c.String(http.StatusOK, "OK")

				case <-ctx.Done():
					t.Logf("Request canceled: %v\n", ctx.Err())
					return ctx.Err()
				}
			})

			// for ping
			b.Echo.GET("/", func(c *echo.Context) error {
				return c.String(http.StatusOK, "Pong")
			})

			host := "localhost"
			port := strconv.Itoa(getFreePort(t))
			srvErr := make(chan error, 1)
			go func() {
				srvErr <- b.ServeAt(host, port)
				close(srvErr)
			}()

			ping := func() bool {
				resp, err := http.Get("http://" + host + ":" + port)
				if err != nil {
					return false
				}
				defer func() {
					_ = resp.Body.Close()
				}()
				return resp.StatusCode == http.StatusOK
			}

			// wait for server to start
			timeout := 5 * time.Second
			timer := time.NewTimer(timeout)
			defer timer.Stop()
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
		waitSrv:
			for {
				select {
				case <-timer.C:
					err := <-srvErr
					t.Fatalf("timeout waiting for server to start: %v", err)
				case <-ticker.C:
					if ping() {
						break waitSrv
					}
				}
			}

			// send sleep request
			type result struct {
				err     error
				success bool
			}
			readyToSleep := make(chan struct{}, 1)
			sleepRlt := make(chan result, 1)
			go func() {
				readyToSleep <- struct{}{}
				close(readyToSleep)
				resp, err := http.Get("http://" + host + ":" + port + "/fake")
				if err != nil {
					sleepRlt <- result{err, false}
					close(sleepRlt)
					return
				}
				defer func() {
					_ = resp.Body.Close()
				}()
				_, _ = io.ReadAll(resp.Body)
				sleepRlt <- result{nil, resp.StatusCode == http.StatusOK}
				close(sleepRlt)
			}()

			// wait for server to receive request
			<-readyToSleep
			time.Sleep(100 * time.Millisecond)

			// measure the time taken for shutdown
			start := time.Now()
			// send SIGTERM to server
			signalTERM(t)

			// check if shutdown is successful
			err := <-srvErr
			gotDur := time.Since(start)
			if (err != nil) != tt.wantErr {
				t.Errorf("Bean.ServeAt() error = %v, wantErr %v", err, tt.wantErr)
			}
			if (gotDur >= sleepDur) != tt.wantLongSdn {
				t.Errorf("shutdown took %v, wantLongSdn %v", gotDur, tt.wantLongSdn)
			}
			// check if server is down
			if ping() {
				t.Fatalf("server is still running after shutdown")
			}

			timer.Reset(timeout)
		waitRlt:
			for {
				select {
				case <-timer.C:
					t.Fatal("timeout waiting for server to start")
				case gotRlt := <-sleepRlt:
					if (gotRlt.err != nil) != tt.wantConnErr {
						t.Errorf("response error = %v, wantErr %v", gotRlt.err, tt.wantConnErr)
					}
					if gotRlt.success != tt.wantSuccess {
						t.Errorf("response success = %v, wantSuccess %v", gotRlt.success, tt.wantSuccess)
					}
					break waitRlt
				}
			}
		})
	}
}

func getFreePort(t *testing.T) int {
	t.Helper()

	if addr, rErr := net.ResolveTCPAddr("tcp", "localhost:0"); rErr != nil {
		t.Fatalf("failed to resolve tcp address: %v", rErr)
	} else {
		if ln, lnErr := net.ListenTCP("tcp", addr); lnErr != nil {
			t.Fatalf("failed to listen on tcp address: %v", lnErr)
		} else {
			defer func() {
				_ = ln.Close()
			}()
			return ln.Addr().(*net.TCPAddr).Port
		}
	}

	t.Fatal("failed to get free port")
	return 0
}

func signalTERM(t *testing.T) {
	t.Helper()

	p, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatalf("failed to find process: %v", err)
	}
	if err := p.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("failed to send signal to process: %v", err)
	}
}

func Test_NewEcho(t *testing.T) {
	tests := []struct {
		name       string
		timeout    time.Duration
		sleepTime  time.Duration
		wantStatus int
		wantBody   string
	}{
		{
			name:       "success",
			timeout:    50 * time.Millisecond,
			sleepTime:  10 * time.Millisecond,
			wantStatus: http.StatusOK,
			wantBody:   "success",
		},
		{
			name:       "timeout exceeded",
			timeout:    10 * time.Millisecond,
			sleepTime:  50 * time.Millisecond,
			wantStatus: http.StatusGatewayTimeout,
			wantBody:   "gateway timeout",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {

			// Arrange
			reset := setConf(t, tt.timeout)
			defer reset()
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			rec := httptest.NewRecorder()

			// Act
			e, closeEcho, err := NewEcho()
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = closeEcho()
			}()
			e.GET("/", func(c *echo.Context) error {
				if err := c.Request().Context().Err(); err != nil {
					return c.String(http.StatusInternalServerError, "unexpected error before sleep")
				}
				time.Sleep(tt.sleepTime)
				if err := c.Request().Context().Err(); err != nil {
					return err
				}
				return c.String(http.StatusOK, "success")
			})
			e.ServeHTTP(rec, req)

			// Assert
			assert.Equal(t, tt.wantStatus, rec.Code)
			assert.Contains(t, rec.Body.String(), tt.wantBody)
		})
	}
}

func setConf(t *testing.T, timeout time.Duration) func() {
	t.Helper()

	originalConf := config.Bean
	viper.SetConfigType("json")
	err := viper.ReadConfig(bytes.NewBufferString(`
	{
		"http": {
			"bodyLimit": "1M",
			"timeout": "` + timeout.String() + `",
      "allowedMethod": ["GET"]
		}
	}`))
	if err != nil {
		t.Fatalf("failed to read config: %v", err)
	}

	if config.Bean == nil {
		config.Bean = &config.Config{}
	}
	if err := viper.Unmarshal(config.Bean); err != nil {
		t.Fatalf("failed to unmarshal config: %v", err)
	}

	return func() {
		config.Bean = originalConf
	}
}

func TestNewEcho_RouterNotFoundAndMethodNotAllowed(t *testing.T) {
	reset := setConf(t, 0) // allowedMethod: ["GET"]
	defer reset()

	e, closeEcho, err := NewEcho()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = closeEcho() }()

	b := &Bean{Echo: e}
	// Same as `ServeAt`: only the default error handler is registered.
	b.UseErrorHandlerFuncs(berror.DefaultErrorHandlerFunc)
	e.HTTPErrorHandler = b.DefaultHTTPErrorHandler()

	ok := func(c *echo.Context) error { return c.String(http.StatusOK, "ok") }
	e.GET("/users", ok)
	e.POST("/users", ok) // POST is not in allowedMethod: not registered
	g := e.Group("/api", func(next echo.HandlerFunc) echo.HandlerFunc { return next })
	g.GET("/items", ok)

	tests := []struct {
		method, path string
		wantCode     int
		wantErrCode  berror.ErrorCode
	}{
		{http.MethodGet, "/users", http.StatusOK, ""},
		{http.MethodGet, "/unknown", http.StatusNotFound, berror.RESOURCE_NOT_FOUND},
		{http.MethodPost, "/users", http.StatusMethodNotAllowed, berror.METHOD_NOT_ALLOWED},
		{http.MethodPost, "/api/items", http.StatusMethodNotAllowed, berror.METHOD_NOT_ALLOWED},
		{http.MethodGet, "/api/unknown", http.StatusNotFound, berror.RESOURCE_NOT_FOUND},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, nil)
			req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)

			assert.Equal(t, tt.wantCode, rec.Code)
			if tt.wantErrCode != "" {
				assert.Contains(t, rec.Body.String(), `"errorCode":"`+string(tt.wantErrCode)+`"`)
			}
		})
	}
}

func newRateLimitTestBean(t *testing.T, cfg client.Config) *Bean {
	t.Helper()
	limiter, err := middleware.NewRateLimiter(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = limiter.Close() })
	b := &Bean{Echo: echo.New(), Config: config.Config{Limiter: cfg}, RateLimiter: limiter}
	b.Echo.Use(limiter.Bind)
	return b
}

func TestRateLimitDisabled(t *testing.T) {
	b := newRateLimitTestBean(t, client.Config{})
	limit, err := middleware.RateLimiterWithConfig(middleware.RateLimiterConfig{KeyExtractor: func(*echo.Context) (string, error) {
		t.Error("disabled limiter extracted an identity")
		return "", nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	b.UseMiddlewares(limit)
	b.Echo.GET("/", func(c *echo.Context) error { return c.NoContent(204) })
	w := httptest.NewRecorder()
	b.Echo.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 204 {
		t.Fatal(w.Code)
	}
}

func TestRateLimitClosedOnShutdown(t *testing.T) {
	cfg := client.Config{On: true, Rate: 100, Burst: 20, Discovery: discovery.Config{Type: "static", Targets: []string{"127.0.0.1:1"}}}
	cfg.LocalFallback.MaxPossibleReplicas = 20
	b := newRateLimitTestBean(t, cfg)
	m, err := middleware.RateLimiterWithConfig(middleware.RateLimiterConfig{KeyExtractor: func(*echo.Context) (string, error) { return "tenant", nil }})
	if err != nil {
		t.Fatal(err)
	}
	invoke := func(next echo.HandlerFunc) error {
		c := b.Echo.NewContext(httptest.NewRequest("GET", "/", nil), httptest.NewRecorder())
		return b.RateLimiter.Bind(m(next))(c)
	}
	closed := func(err error) bool {
		var he *echo.HTTPError
		return errors.As(err, &he) && errors.Is(err, client.ErrClosed)
	}
	b.ShutdownSrv = append(b.ShutdownSrv, func() error {
		if err := invoke(func(c *echo.Context) error { return c.NoContent(204) }); closed(err) {
			t.Error("SDK was closed before handlers drained")
		}
		return nil
	})
	b.CleanupDBs = append(b.CleanupDBs, func() error {
		if err := invoke(func(*echo.Context) error { t.Error("closed client admitted request"); return nil }); !closed(err) {
			t.Error("SDK was not closed between drain and database cleanup", err)
		}
		return nil
	})
	if err := b.ShutdownAll(); err != nil {
		t.Fatal(err)
	}
	if err := invoke(func(*echo.Context) error { t.Error("closed client admitted request"); return nil }); !closed(err) {
		t.Fatal("SDK survived shutdown", err)
	}
}

func TestRateLimitDecisionAbsent(t *testing.T) {
	b := newRateLimitTestBean(t, client.Config{})
	m, err := middleware.RateLimiterWithConfig(middleware.RateLimiterConfig{KeyExtractor: func(*echo.Context) (string, error) { return "tenant", nil }})
	if err != nil {
		t.Fatal(err)
	}
	c := b.Echo.NewContext(httptest.NewRequest("GET", "/", nil), httptest.NewRecorder())
	if _, ok := middleware.RateLimitDecision(c); ok {
		t.Fatal("uninitialized context had a decision")
	}
	if err := b.RateLimiter.Bind(m(func(c *echo.Context) error {
		if _, ok := middleware.RateLimitDecision(c); ok {
			t.Fatal("disabled middleware created a decision")
		}
		return nil
	}))(c); err != nil {
		t.Fatal(err)
	}
}
