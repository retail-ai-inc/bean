# Rate limiting

Bean creates one shared TCP binary limiter SDK during `bean.New()`, binds it to requests, and closes it after handlers drain. Use the public `github.com/retail-ai-inc/bean/v3/middleware` package for route policy. The [runnable API example](../examples/rate-limit-api) includes authentication, custom JSON and shutdown.

## Configure

Load this configuration before `bean.New()` and keep it immutable while running:

```json
"limiter": {
  "on": true,
  "rate": 100,
  "burst": 20,
  "discovery": {
    "type": "static",
    "timeout": "5ms",
    "targets": ["127.0.0.1:9090"]
  },
  "localFallback": {
    "maxPossibleReplicas": 20
  }
}
```

Match rate/burst with the limiter server. Rate is tokens/second per canonical client ID; burst is the maximum balance. Invalid enabled configuration stops startup; `on:false` creates no SDK resources.

The top-level section is `limiter`. The retired `rateLimitClient` section is rejected during config loading so it cannot silently disable checks.

`discovery.timeout` accepts Go duration strings such as `"10ms"`. Omitted/empty uses **5 ms** per decision, including queueing, batching and network I/O. It must be positive and greater than the 250 µs batch wait. Earlier request-context deadlines still apply. Bean passes this setting to its shared SDK at initialization; route middleware needs no timeout field. EndpointSlice API/watch timeouts are separate.

Static targets are individual instances (`host:port`, `tcp://` or `tls://`). For Kubernetes, use `{"type":"k8s","targets":["api/bean-limiter"]}`, the Service port named `limiter`, and a service account with namespace EndpointSlice `get/list/watch` permissions. See the limiter [deployment and RBAC example](https://github.com/retail-ai-inc/limiter/blob/main/examples/k8s.yaml). All API instances need consistent membership.

Checks use TCP port 9090; HTTP probes use 9091 (`/healthz`, `/readyz`). Kubernetes discovery uses plain TCP and requires private networking/access controls. Static TLS targets verify certificates and hostnames; configure server `tlsCertFile`/`tlsKeyFile`.

## Register after authentication

Configuration initializes the client; install middleware to enforce quotas:

```go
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
    return err
}
api := b.Echo.Group("/api", authenticationMiddleware, limit)
api.GET("/orders", ordersHandler)
```

`KeyExtractor` returns a verified canonical client/tenant ID and is required even when checks are disabled. Optional `Skipper` uses Echo's `middleware.Skipper` type; returning `true` bypasses identity extraction and quota consumption. When omitted, every request is checked. For global enforcement, use `b.UseMiddlewares(limit)` after global authentication and exempt health routes with:

```go
Skipper: func(c *echo.Context) bool {
    return c.Path() == "/healthz" || c.Path() == "/readyz"
},
```

Add this field to `RateLimiterConfig` when needed. Install one check per request. Server/client settings remain in `env.json`; the middleware config controls request policy only.

## Responses and decisions

Admission calls the next handler. Denial returns an Echo `429` error and sets `Retry-After` in rounded-up seconds. SDK errors return `503`; invalid IDs return `400`. Extractor errors pass through.

Your application controls the response body. Register `b.UseErrorHandlerFuncs` before serving to format errors, including denials. Read the original decision in either that handler or an admitted route:

```go
if d, ok := middleware.RateLimitDecision(c); ok {
    response["rateLimit"] = map[string]any{
        "allowed": d.Allowed,
        "remaining": d.Remaining,
        "retryAfterMs": d.RetryAfterMs,
        "source": d.Source,
    }
}
```

Remaining tokens are a snapshot; retry delay is milliseconds. Source is `remote` or `localFallback`. This accessor consumes no token and returns `false` for disabled/skipped checks or failures without a decision. See the [example's JSON handler](../examples/rate-limit-api/main.go).

## Fallback and lifecycle

The default decision budget is 5 ms with a 250 µs batch wait. Availability failures allow local fallback at `rate / maxPossibleReplicas`, with burst one per ID per SDK. The replica bound counts **API/SDK instances**, including rolling-update overlap. Quota denials, malformed replies and caller cancellation do not grant fallback permission; ambiguous checks are never replayed.

State is in memory. Restarts, ownership changes, inconsistent membership and mixed fallback/remote decisions can over-admit. This does not provide a strict global quota guarantee. `b.ShutdownAll()` drains handlers before closing the SDK.

Without Bean, create `middleware.NewRateLimiter(cfg)`, register `e.Use(owner.Bind)` before the adapter, and close the owner after handlers drain. Missing binding returns `503`.

Bean pins [limiter v0.3.0](https://github.com/retail-ai-inc/limiter/releases/tag/v0.3.0). Use `limiter.discovery.timeout` for the decision budget. Verify release builds with `GOWORK=off go build -mod=readonly ./...`. For SDK development, use an ignored local workspace with `go work init . ../limiter`.
