package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"

	"github.com/labstack/echo/v4"
	"github.com/retail-ai-inc/bean/v2"
	"github.com/retail-ai-inc/bean/v2/config"
	"github.com/retail-ai-inc/bean/v2/middleware"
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
	b := bean.New()

	// Register before ServeAt adds Bean's default error handler.
	// A returned middleware error reaches this application-owned JSON handler.
	b.UseErrorHandlerFuncs(func(err error, c echo.Context) (bool, error) {
		status := http.StatusInternalServerError
		message := http.StatusText(status)
		var he *echo.HTTPError
		if errors.As(err, &he) {
			status = he.Code
			message = http.StatusText(status)
			if public, ok := he.Message.(string); ok {
				message = public
			}
		}
		if status >= http.StatusInternalServerError {
			c.Logger().Error(err)
		}
		body := echo.Map{"error": echo.Map{"status": status, "message": message}}
		addRateLimit(c, body)
		return true, c.JSON(status, body)
	})

	// Bean initialized the shared SDK from env.json; only route policy is needed.
	limit, err := middleware.RateLimiterWithConfig(middleware.RateLimiterConfig{
		KeyExtractor: func(c echo.Context) (string, error) {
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

	b.Echo.GET("/healthz", func(c echo.Context) error {
		return c.JSON(http.StatusOK, echo.Map{"status": "ok"})
	})
	api := b.Echo.Group("/api", authenticate(apiKey), limit)
	api.GET("/orders", func(c echo.Context) error {
		body := echo.Map{"data": []echo.Map{{"id": "order-123", "status": "pending"}}}
		addRateLimit(c, body)
		return c.JSON(http.StatusOK, body)
	})

	// SIGINT/SIGTERM drains handlers, then closes the shared limiter client.
	return b.ServeAt(cfg.HTTP.Host, cfg.HTTP.Port)
}

func authenticate(apiKey string) echo.MiddlewareFunc {
	expected := sha256.Sum256([]byte(apiKey))
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			provided := sha256.Sum256([]byte(c.Request().Header.Get("X-API-Key")))
			if subtle.ConstantTimeCompare(provided[:], expected[:]) != 1 {
				return echo.NewHTTPError(http.StatusUnauthorized, "invalid API key")
			}
			// In a real service, resolve the verified credential to its client/tenant ID.
			c.Set("clientId", "demo-client")
			return next(c)
		}
	}
}

func addRateLimit(c echo.Context, body echo.Map) {
	if d, ok := middleware.RateLimitDecision(c); ok {
		body["rateLimit"] = echo.Map{
			"allowed":      d.Allowed,
			"remaining":    d.Remaining,
			"retryAfterMs": d.RetryAfterMs,
			"source":       d.Source,
		}
	}
}
