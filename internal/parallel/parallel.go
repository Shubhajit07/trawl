// Package parallel runs work concurrently over a slice.
//
// It exists because both scanning and duplicate detection are bound by network
// latency rather than by CPU: a directory listing or a file read over NFS spends
// nearly all its time waiting for the server. Running many of them at once is
// what makes either operation bearable on a NAS, and both want the same shape of
// concurrency, so it is written once here.
package parallel

import "sync"

// Map applies fn to every item using a fixed pool of workers, and returns the
// results in the same order as items.
//
// A fixed pool rather than a goroutine per item, because a large NAS has tens of
// thousands of directories in a single level, and this way the number of
// goroutines — and therefore the number of simultaneous requests to the file
// server — is exactly workers.
//
// There is no lock on the results slice because each worker only ever writes to
// the index it pulled off the queue, and no two workers get the same index.
// Preserving input order also keeps callers deterministic, which matters for
// anything whose output a person compares between runs.
func Map[T any, R any](items []T, workers int, fn func(T) R) []R {
	if workers < 1 {
		workers = 1
	}

	results := make([]R, len(items))
	queue := make(chan int) // unbuffered: workers pull as they finish

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range queue {
				results[i] = fn(items[i])
			}
		}()
	}

	// The caller's goroutine feeds the queue. Workers are always draining it, so
	// this cannot deadlock.
	for i := range items {
		queue <- i
	}
	close(queue)
	wg.Wait()

	return results
}
