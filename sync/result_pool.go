// Package sync provides ways to execute multiple tasks concurrently
// while synchronously managing them at the same time.
package sync

import (
	"context"
	"net/http"
	"net/url"

	"github.com/getsentry/sentry-go"
	"github.com/sourcegraph/conc/panics"
	"github.com/sourcegraph/conc/pool"
)

type resultPoolValue[T any] struct {
	value  T
	failed bool
}

type ResultPool[T any] struct {
	pool           *pool.ResultContextPool[resultPoolValue[T]]
	span           *sentry.Span
	collectErrored bool
}

type ResultPoolOption func(*resultPoolOptions)

type resultPoolOptions struct {
	pl                 poolOptions
	collectErroredRlts bool
}

func WithRltMaxGoroutines(max int) ResultPoolOption {
	return func(opts *resultPoolOptions) {
		opts.pl.max = max
	}
}

func WithRltRequest(req *http.Request) ResultPoolOption {
	return func(opts *resultPoolOptions) {
		opts.pl.req = req
	}
}

func WithRltCancelOnFirstErr() ResultPoolOption {
	return func(opts *resultPoolOptions) {
		opts.pl.cancelOnFirstErr = true
	}
}

func WithCollectErroredRlts() ResultPoolOption {
	return func(opts *resultPoolOptions) {
		opts.collectErroredRlts = true
	}
}

func NewResultPool[T any](ctx context.Context, opts ...ResultPoolOption) ResultPool[T] {

	// set default options
	plOpts := &resultPoolOptions{
		pl: poolOptions{
			req: &http.Request{
				Method: "",
				URL:    &url.URL{},
			},
			max:              0,
			cancelOnFirstErr: false,
		},
		collectErroredRlts: false,
	}

	for _, opt := range opts {
		opt(plOpts)
	}

	// set sentry transaction or span
	span := setSpan(ctx, plOpts.pl.req)
	if span != nil {
		ctx = span.Context()
	}

	var pl *pool.ResultContextPool[resultPoolValue[T]]
	if plOpts.pl.cancelOnFirstErr {
		pl = pool.NewWithResults[resultPoolValue[T]]().WithContext(ctx).WithFirstError().WithCancelOnError()
	} else {
		pl = pool.NewWithResults[resultPoolValue[T]]().WithErrors().WithContext(ctx)
	}
	// Filter locally: conc's error filtering can discard successful trailing results.
	pl = pl.WithCollectErrored()
	if plOpts.pl.max > 0 {
		pl.WithMaxGoroutines(plOpts.pl.max)
	}

	return ResultPool[T]{
		pool:           pl,
		span:           span,
		collectErrored: plOpts.collectErroredRlts,
	}
}

func (p *ResultPool[T]) Go(f func(ctx context.Context) (T, error)) {
	p.pool.Go(func(ctx context.Context) (result resultPoolValue[T], err error) {
		// recover the panic
		var catcher panics.Catcher
		defer func() {
			if r := catcher.Recovered(); r != nil {
				err = r.AsError()
				capturePanic(ctx, err)
			}
			result.failed = err != nil
		}()

		// execute the task and catch panic if any
		catcher.Try(func() {
			result.value, err = f(ctx)
		})

		return result, err
	})
}

func (p *ResultPool[T]) Wait() ([]T, error) {
	defer func() {
		if p.span != nil {
			p.span.Finish()
		}
	}()

	results, err := p.pool.Wait()
	var values []T
	for _, result := range results {
		if p.collectErrored || !result.failed {
			values = append(values, result.value)
		}
	}
	return values, err
}
