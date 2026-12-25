package cli

import (
	"context"
	"runtime"

	"github.com/ozgurcd/gograph/internal/parser"
)

// parseFiles runs parse for every index below count on several goroutines and
// returns a function that waits for the next result, in the order of the
// indexes. Parsing stays only a little ahead of the caller, so that the
// results of a large repository do not all wait in memory. It stops when ctx
// is done; the caller cancels ctx when it does not take every result.
func parseFiles(ctx context.Context, count int, parse func(index int) (*parser.FileResult, error)) func() (*parser.FileResult, error) {
	type outcome struct {
		result *parser.FileResult
		err    error
	}
	workers := runtime.GOMAXPROCS(0)
	waiting := make(chan chan outcome, 2*workers)
	running := make(chan struct{}, workers)
	go func() {
		defer close(waiting)
		for index := range count {
			ready := make(chan outcome, 1)
			select {
			case waiting <- ready:
			case <-ctx.Done():
				return
			}
			running <- struct{}{}
			go func() {
				defer func() { <-running }()
				result, err := parse(index)
				ready <- outcome{result, err}
			}()
		}
	}()
	return func() (*parser.FileResult, error) {
		ready, ok := <-waiting
		if !ok {
			return nil, context.Cause(ctx)
		}
		done := <-ready
		return done.result, done.err
	}
}
