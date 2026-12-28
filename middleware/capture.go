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
	bctx "github.com/retail-ai-inc/bean/v3/context"

	"github.com/getsentry/sentry-go"
	sentryecho "github.com/getsentry/sentry-go/echo"
	"github.com/labstack/echo/v5"
)

// SetHubToContext sets the sentry hub to the context.
var SetHubToContext = func(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {

		ctx := c.Request().Context()

		if sentry.GetHubFromContext(ctx) == nil {
			if hub := sentryecho.GetHubFromContext(c); hub != nil {
				// Set sentry hub to the context as well as the echo context if not found.
				// so that you can take it out from the context, too.
				ctx = sentry.SetHubOnContext(ctx, hub)
			}
		}

		if _, ok := bctx.GetRequest(ctx); !ok {
			// Set request to the context as well as the echo context if not found.
			// The request may be used later for tracing an aync task spawned by the request.
			ctx = bctx.SetRequest(ctx, c.Request())
		}

		c.SetRequest(c.Request().WithContext(ctx))

		return next(c)
	}
}
