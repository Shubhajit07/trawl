package scan

import "sync"

// mapConcurrent applies fn to every item using a fixed pool of workers, and
// returns the results in the same order as items.
//
// This is the only piece of concurrency machinery in the scanner, on purpose.
// The obvious alternative — one goroutine per directory, limited by a semaphore
// — spawns as many goroutines as there are directories, which on a large NAS
// means tens of thousands of them alive at once. A fixed pool instead keeps the
// number of goroutines, and therefore the number of simultaneous requests to
// the file server, exactly equal to workers.
//
// There is no lock on results because each worker only ever writes to the index
// it pulled off the queue, and no two workers get the same index.
func mapConcurrent[T any, R any](items []T, workers int, fn func(T) R) []R {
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
