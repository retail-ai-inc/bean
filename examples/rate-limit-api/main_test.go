package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v5"
)

func TestAuthenticate(t *testing.T) {
	const key = "test-api-key"
	for _, tc := range []struct {
		name     string
		expected string
		provided string
		allowed  bool
	}{
		{name: "valid", expected: key, provided: key, allowed: true},
		{name: "missing", expected: key},
		{name: "incorrect", expected: key, provided: "test-api-keX"},
		{name: "shorter", expected: key, provided: "test-api-ke"},
		{name: "longer", expected: key, provided: key + "x"},
		{name: "empty configuration"},
		{name: "empty configuration with credential", provided: key},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := echo.New()
			req := httptest.NewRequest(http.MethodGet, "/api/orders", nil)
			if tc.provided != "" {
				req.Header.Set("X-API-Key", tc.provided)
			}
			c := e.NewContext(req, httptest.NewRecorder())
			called := false
			err := authenticate(tc.expected)(func(c *echo.Context) error {
				called = true
				if got := c.Get("clientId"); got != "demo-client" {
					t.Errorf("authenticated identity = %v, want demo-client", got)
				}
				return nil
			})(c)
			if tc.allowed {
				if err != nil || !called {
					t.Fatalf("valid credential: handler called = %v, error = %v", called, err)
				}
				return
			}
			var he *echo.HTTPError
			if !errors.As(err, &he) || he.Code != http.StatusUnauthorized {
				t.Fatalf("invalid credential: error = %v, want HTTP 401", err)
			}
			if called || c.Get("clientId") != nil {
				t.Fatal("invalid credential reached the handler or received an identity")
			}
		})
	}
}
