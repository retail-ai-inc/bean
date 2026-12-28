package main

import (
	"crypto/subtle"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"

	"github.com/labstack/echo/v5"
	"github.com/retail-ai-inc/bean/v3"
	"github.com/retail-ai-inc/bean/v3/config"
	"github.com/retail-ai-inc/bean/v3/middleware"
)

func main() {
	if err := run(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run() error {
	path := flag.String("config", "examples/rate-limit-api/env.json", "API configuration file")
	flag.Parse()
	apiKey := os.Getenv("API_KEY")
	if apiKey == "" {
		return fmt.Errorf("API_KEY must be set")
	}
	cfg, err := config.LoadConfig(*path)
	if err != nil {
		return err
	}
	b, err := bean.New()
	if err != nil {
		return err
	}

	// Register before ServeAt adds Bean's default error handler.
	// A returned middleware error reaches this application-owned JSON handler.
	b.UseErrorHandlerFuncs(func(err error, c *echo.Context) (bool, error) {
		status := http.StatusInternalServerError
		message := http.StatusText(status)
		var he *echo.HTTPError
		if errors.As(err, &he) {
			status = he.Code
			message = http.StatusText(status)
			if he.Message != "" {
				message = he.Message
			}
		} else if code := echo.StatusCode(err); code != 0 {
			status = code
			message = http.StatusText(status)
		}
		if status >= http.StatusInternalServerError {
			c.Logger().Error(err.Error())
		}
		body := map[string]any{"error": map[string]any{"status": status, "message": message}}
		addRateLimit(c, body)
		return true, c.JSON(status, body)
	})

	// Bean initialized the shared SDK from env.json; only route policy is needed.
	limit, err := middleware.RateLimiterWithConfig(middleware.RateLimiterConfig{
		KeyExtractor: func(c *echo.Context) (string, error) {
			id, ok := c.Get("clientId").(string)
			if !ok || id == "" {
				return "", echo.NewHTTPError(http.StatusUnauthorized, "client identity required")
			}
			return id, nil
		},
	})
	if err != nil {
		return errors.Join(err, b.ShutdownAll())
	}

	b.Echo.GET("/healthz", func(c *echo.Context) error {
		return c.JSON(http.StatusOK, map[string]any{"status": "ok"})
	})
	api := b.Echo.Group("/api", authenticate(apiKey), limit)
	api.GET("/orders", func(c *echo.Context) error {
		body := map[string]any{"data": []map[string]any{{"id": "order-123", "status": "pending"}}}
		addRateLimit(c, body)
		return c.JSON(http.StatusOK, body)
	})

	// SIGINT/SIGTERM drains handlers, then closes the shared limiter client.
	return b.ServeAt(cfg.HTTP.Host, cfg.HTTP.Port)
}

func authenticate(apiKey string) echo.MiddlewareFunc {
	expected := []byte(apiKey)
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			provided := []byte(c.Request().Header.Get("X-API-Key"))
			if len(expected) == 0 || subtle.ConstantTimeCompare(provided, expected) != 1 {
				return echo.NewHTTPError(http.StatusUnauthorized, "invalid API key")
			}
			// In a real service, resolve the verified credential to its client/tenant ID.
			c.Set("clientId", "demo-client")
			return next(c)
		}
	}
}

func addRateLimit(c *echo.Context, body map[string]any) {
	if d, ok := middleware.RateLimitDecision(c); ok {
		body["rateLimit"] = map[string]any{
			"allowed":      d.Allowed,
			"remaining":    d.Remaining,
			"retryAfterMs": d.RetryAfterMs,
			"source":       d.Source,
		}
	}
}
