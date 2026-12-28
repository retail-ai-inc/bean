package bean

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A panicking request must be counted in the Prometheus metrics as 500.
func TestNewEcho_PanicIsCountedInMetrics(t *testing.T) {
	conf := validTestConfig()
	conf.Prometheus.On = true
	useConfig(t, conf)

	e, closeEcho, err := NewEcho()
	require.NoError(t, err)
	t.Cleanup(func() { _ = closeEcho() })

	e.GET("/panic", func(c *echo.Context) error { panic("boom") })
	e.GET("/ok", func(c *echo.Context) error { return c.String(http.StatusOK, "ok") })

	for _, path := range []string{"/panic", "/ok"} {
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if path == "/panic" {
			assert.Equal(t, http.StatusInternalServerError, rec.Code)
		}
	}

	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)

	assert.True(t, hasMetric(rec.Body.String(), "echo_requests_total", `code="500"`, `url="/panic"`), rec.Body.String())
	assert.True(t, hasMetric(rec.Body.String(), "echo_requests_total", `code="200"`, `url="/ok"`), rec.Body.String())
	assert.Contains(t, rec.Body.String(), "go_goroutines ")
	assert.Contains(t, rec.Body.String(), "process_cpu_seconds_total ")
	assert.Contains(t, rec.Body.String(), "promhttp_metric_handler_requests_total")
}

func TestNewEcho_ReinitializesPrometheus(t *testing.T) {
	conf := validTestConfig()
	conf.Prometheus.On = true
	conf.Prometheus.Subsystem = "reopen"
	useConfig(t, conf)

	for range 2 {
		var e *echo.Echo
		var closeEcho func() error
		var err error
		require.NotPanics(t, func() { e, closeEcho, err = NewEcho() })
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, closeEcho()) })
		e.GET("/ok", func(c *echo.Context) error { return c.NoContent(http.StatusOK) })
		e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/ok", nil))
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		assert.True(t, hasMetric(rec.Body.String(), "reopen_requests_total", `url="/ok"`, "} 1"), rec.Body.String())
		require.NoError(t, closeEcho())
	}
}

func TestNewEcho_PrometheusInstancesAreIsolated(t *testing.T) {
	conf := validTestConfig()
	conf.Prometheus.On = true
	useConfig(t, conf)
	e1, closeFirst, err := NewEcho()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, closeFirst()) })
	e2, closeSecond, err := NewEcho()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, closeSecond()) })

	e1.GET("/first", func(c *echo.Context) error { return c.NoContent(http.StatusOK) })
	e2.GET("/second", func(c *echo.Context) error { return c.NoContent(http.StatusOK) })
	e1.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/first", nil))
	e2.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/second", nil))
	for i, e := range []*echo.Echo{e1, e2} {
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		own, other := "/first", "/second"
		if i == 1 {
			own, other = other, own
		}
		assert.True(t, hasMetric(rec.Body.String(), "echo_requests_total", `url="`+own+`"`, "} 1"), rec.Body.String())
		assert.NotContains(t, rec.Body.String(), `url="`+other+`"`)
	}
	require.NoError(t, closeFirst())
	rec := httptest.NewRecorder()
	e2.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestNewEcho_PrometheusPreservesGlobalMetrics(t *testing.T) {
	global := prometheus.NewRegistry()
	custom := prometheus.NewGauge(prometheus.GaugeOpts{Name: "application_custom", Help: "Application metric."})
	custom.Set(42)
	require.NoError(t, global.Register(custom))
	origRegisterer, origGatherer := prometheus.DefaultRegisterer, prometheus.DefaultGatherer
	prometheus.DefaultRegisterer, prometheus.DefaultGatherer = global, global
	t.Cleanup(func() { prometheus.DefaultRegisterer, prometheus.DefaultGatherer = origRegisterer, origGatherer })
	conf := validTestConfig()
	conf.Prometheus.On = true
	useConfig(t, conf)
	e, closeEcho, err := NewEcho()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, closeEcho()) })
	e.GET("/ok", func(c *echo.Context) error { return c.NoContent(http.StatusOK) })
	e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/ok", nil))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "application_custom 42")
	assert.True(t, hasMetric(rec.Body.String(), "echo_requests_total", `url="/ok"`))
	families, err := global.Gather()
	require.NoError(t, err)
	require.Len(t, families, 1, "instance metrics must not pollute the global registry")
	assert.Equal(t, "application_custom", families[0].GetName())
}

func TestNewEcho_InvalidPrometheusSubsystemReturnsError(t *testing.T) {
	conf := validTestConfig()
	conf.Prometheus.On = true
	conf.Prometheus.Subsystem = "invalid\xffsubsystem"
	useConfig(t, conf)
	var e *echo.Echo
	var closeEcho func() error
	var err error
	require.NotPanics(t, func() { e, closeEcho, err = NewEcho() })
	require.ErrorContains(t, err, "prometheus initialization failed")
	assert.Nil(t, e)
	assert.Nil(t, closeEcho)
}

func hasMetric(body, name string, labels ...string) bool {
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, name+"{") {
			continue
		}
		ok := true
		for _, l := range labels {
			if !strings.Contains(line, l) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}
