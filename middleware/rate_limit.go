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
	"errors"
	"net/http"
	"strconv"

	"github.com/labstack/echo/v4"
	echoMiddleware "github.com/labstack/echo/v4/middleware"
	"github.com/retail-ai-inc/limiter/client"
	"github.com/retail-ai-inc/limiter/protocol"
)

const (
	rateLimitDecisionContextKey = "bean.rateLimit.decision"
	rateLimiterContextKey       = "bean.rateLimit.owner"
)

type rateLimitClient interface {
	client.Admitter
	Close() error
}

// RateLimiter owns one initialized SDK client. Its zero value disables checks.
// Use NewRateLimiter to enable checks. Bean initializes, binds, and closes its
// own instance automatically; standalone Echo applications must do so themselves.
type RateLimiter struct {
	client rateLimitClient
}

// RateLimiterConfig defines request policy for Bean's initialized limiter.
// SDK settings and lifecycle are managed separately by NewRateLimiter or Bean.
type RateLimiterConfig struct {
	// Skipper bypasses checks when it returns true. Nil checks every request.
	Skipper echoMiddleware.Skipper
	// KeyExtractor returns the authenticated canonical quota identity. Required
	// even when the limiter is disabled.
	KeyExtractor func(echo.Context) (string, error)
}

// NewRateLimiter validates enabled configuration and creates one shared SDK.
// Disabled configuration creates no SDK resources. Configuration is immutable
// after construction; route registration never creates or replaces clients.
func NewRateLimiter(config client.Config) (*RateLimiter, error) {
	r := &RateLimiter{}

	if config.On {
		sdk, err := client.New(config)
		if err != nil {
			return nil, err
		}
		r.client = sdk
	}

	return r, nil
}

// Bind attaches this initialized limiter to requests. Install globally before
// rate-limit adapters. Bean does this during New, including when checks are off.
func (r *RateLimiter) Bind(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		c.Set(rateLimiterContextKey, r)
		return next(c)
	}
}

// Close releases the SDK after handlers drain. It is safe on a nil or disabled
// limiter and on repeated calls. Bean calls it during ShutdownAll.
func (r *RateLimiter) Close() error {
	if r == nil || r.client == nil {
		return nil
	}

	return r.client.Close()
}

// RateLimitDecision returns the original check result, including denials. The
// presence flag is false for disabled/skipped checks or errors without a decision.
func RateLimitDecision(c echo.Context) (client.Decision, bool) {
	d, ok := c.Get(rateLimitDecisionContextKey).(client.Decision)
	return d, ok
}

// RateLimiterWithConfig adapts Bean's initialized limiter to a Bean route.
// Install after authentication and extract the canonical client, tenant, or user ID,
// or IP address. The extractor is required even when checks are disabled. A skipper can
// exempt routes. A missing binding fails closed instead of bypassing checks.
func RateLimiterWithConfig(config RateLimiterConfig) (echo.MiddlewareFunc, error) {
	if config.KeyExtractor == nil {
		return nil, errors.New("rate limit key extractor is required")
	}
	if config.Skipper == nil {
		config.Skipper = echoMiddleware.DefaultSkipper
	}

	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			if config.Skipper(c) {
				return next(c)
			}

			r, ok := c.Get(rateLimiterContextKey).(*RateLimiter)
			if !ok || r == nil {
				return echo.NewHTTPError(http.StatusServiceUnavailable, "rate limit service unavailable").SetInternal(errors.New("rate limiter is not bound to this request"))
			}

			if r.client == nil {
				return next(c)
			}

			id, err := config.KeyExtractor(c)
			if err != nil {
				return err
			}

			if !protocol.ValidClientID(id) {
				return echo.NewHTTPError(http.StatusBadRequest, "invalid client identity")
			}

			d, err := r.client.Allow(c.Request().Context(), id)
			if err != nil {
				return echo.NewHTTPError(http.StatusServiceUnavailable, "rate limit service unavailable").SetInternal(err)
			}

			c.Set(rateLimitDecisionContextKey, d)
			c.Set("bean.rateLimit.source", d.Source)
			if d.Allowed {
				return next(c)
			}

			seconds := d.RetryAfterMs / 1000
			if d.RetryAfterMs%1000 != 0 {
				seconds++
			}

			c.Response().Header().Set("Retry-After", strconv.FormatInt(max(1, seconds), 10))
			return echo.NewHTTPError(http.StatusTooManyRequests, "rate limit exceeded")
		}
	}, nil
}
