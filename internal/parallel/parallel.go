// Package parallel runs independent file checks on a few goroutines.
package parallel

import (
	"runtime"
	"sync"
	"sync/atomic"
)

// maxWorkers keeps one command from loading a busy or shared machine; more
// workers gain little on file metadata and small reads.
const maxWorkers = 8

// For calls do once for every index below n and returns when all calls have
// returned. Calls run concurrently, so each must write only its own results.
func For(n int, do func(index int)) {
	var next atomic.Int64
	var workers sync.WaitGroup
	for range min(n, maxWorkers, runtime.GOMAXPROCS(0)) {
		workers.Go(func() {
			for index := int(next.Add(1)) - 1; index < n; index = int(next.Add(1)) - 1 {
				do(index)
			}
		})
	}
	workers.Wait()
}
