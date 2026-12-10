package daemon

import "sync"

// duckQueue runs ducking operations in strict FIFO order on a background
// goroutine so neither recording onset nor transcription queueing waits on
// external sound-server subprocesses (wpctl/pactl) or network OSC mixers.
//
// Because the worker exits whenever the queue drains and restarts on the next
// Enqueue, a Daemon that is constructed without calling Run leaks no goroutine.
type duckQueue struct {
	mu      sync.Mutex
	cond    *sync.Cond
	items   []func()
	running bool
}

func newDuckQueue() *duckQueue {
	q := &duckQueue{}
	q.cond = sync.NewCond(&q.mu)
	return q
}

// Enqueue appends fn to the FIFO queue and returns immediately without waiting
// for fn to run.
func (q *duckQueue) Enqueue(fn func()) {
	q.mu.Lock()
	q.items = append(q.items, fn)
	if !q.running {
		q.running = true
		go q.drain()
	}
	q.mu.Unlock()
}

// Wait blocks until all queued and in-flight operations have completed.
func (q *duckQueue) Wait() {
	q.mu.Lock()
	for q.running || len(q.items) > 0 {
		q.cond.Wait()
	}
	q.mu.Unlock()
}

func (q *duckQueue) drain() {
	for {
		q.mu.Lock()
		if len(q.items) == 0 {
			q.running = false
			q.cond.Broadcast()
			q.mu.Unlock()
			return
		}
		fn := q.items[0]
		q.items[0] = nil
		q.items = q.items[1:]
		if len(q.items) == 0 {
			q.items = nil
		}
		q.mu.Unlock()

		fn()
	}
}
