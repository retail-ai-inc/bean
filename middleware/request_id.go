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
	sentryecho "github.com/getsentry/sentry-go/echo"
	"github.com/labstack/echo/v5"
	bctx "github.com/retail-ai-inc/bean/v3/context"
)

var RequestIDHandler = func(c *echo.Context, requestID string) {
	// Set the request ID in the request header if not set.
	if v := c.Request().Header.Get(echo.HeaderXRequestID); v == "" {
		c.Request().Header.Set(echo.HeaderXRequestID, requestID)
	}

	// Set the request ID in the echo context if not set.
	if v, ok := c.Get(echo.HeaderXRequestID).(string); !ok || v == "" {
		c.Set(echo.HeaderXRequestID, requestID)
	}

	ctx := c.Request().Context()

	if _, ok := bctx.GetRequestID(ctx); !ok {
		// Set the request ID in the context as well if not found.
		ctx = bctx.SetRequestID(ctx, requestID)
	}

	// Tag the request-scoped sentry hub so events can be searched by the same ID as the logs.
	// Only the hub cloned per request by sentryecho is tagged, never a shared hub.
	if hub := sentryecho.GetHubFromContext(c); hub != nil {
		if id, ok := bctx.GetRequestID(ctx); ok {
			hub.Scope().SetTag("request_id", id)
		}
	}

	c.SetRequest(c.Request().WithContext(ctx))
}
