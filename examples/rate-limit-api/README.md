# Rate-limited API

Run from this Bean checkout with Go 1.26.12 (or Go 1.27.5 or newer on the 1.27 branch). This middleware API requires the current Bean checkout; the SDK and server use published limiter v0.3.0.

Start the released limiter server with the example's `limiter`/`admin` settings:

```sh
GOWORK=off go run github.com/retail-ai-inc/limiter/cmd/limiter@v0.3.0 -config examples/rate-limit-api/limiter.json
```

In another terminal, start the API:

```sh
export API_KEY='replace-with-a-long-random-value'
GOWORK=off go run ./examples/rate-limit-api -config examples/rate-limit-api/env.json
```

```sh
curl -i -H 'X-API-Key: replace-with-a-long-random-value' http://127.0.0.1:8080/api/orders
```

Authenticated requests share the `demo-client` quota: burst two, refilling at two tokens/second. Repeat quickly for `429` with `Retry-After`. Missing/invalid credentials receive JSON `401`; `/healthz` is unmetered.

```json
{"data":[{"id":"order-123","status":"pending"}],"rateLimit":{"allowed":true,"remaining":1,"retryAfterMs":0,"source":"remote"}}
```

```json
{"error":{"status":429,"message":"rate limit exceeded"},"rateLimit":{"allowed":false,"remaining":0,"retryAfterMs":497,"source":"remote"}}
```

The retry delay varies. [main.go](main.go) passes a `middleware.RateLimiterConfig` with the authenticated `KeyExtractor` to `middleware.RateLimiterWithConfig`, and uses `middleware.RateLimitDecision` in application-owned success/error JSON. `Skipper` is optional; health is outside the protected group here. Bean manages the shared client and shutdown; SIGINT/SIGTERM drains handlers first.

For your service, use a verified canonical identity, match server/client rate and burst, and set `maxPossibleReplicas` to the maximum simultaneous API/SDK instances including rollout overlap. See [Rate limiting](../../docs/RATE-LIMITING.md) for discovery, fallback and TLS.

Set `limiter.discovery.timeout` in `env.json` to change the per-check budget, for example `"10ms"`. The example uses `"5ms"`; omitted/empty also defaults to 5 ms. Restart the API after changing client settings.
