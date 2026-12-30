package dispatcher

import (
	"context"
	"log"
	"sync"
)

// Job represents a single unit of work tied to an optional chat ordering key.
type Job struct {
	Key int64 // chat ID (0 means unkeyed / global)
	Fn  func(ctx context.Context)
}

// Pool runs update handlers concurrently across a fixed number of workers
// while preserving strict ordering for jobs that share the same non-zero chat Key.
type Pool struct {
	workers int
	queue   chan Job
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup

	mu       sync.RWMutex
	keyMu    sync.Mutex
	keyLocks map[int64]*keyMutex
	closed   bool
}

type keyMutex struct {
	mu   sync.Mutex
	refs int
}

// New creates and starts a bounded worker pool.
func New(parent context.Context, workers, queueSize int) *Pool {
	if workers < 1 {
		workers = 1
	}
	if queueSize < workers {
		queueSize = workers * 16
	}
	ctx, cancel := context.WithCancel(parent)
	p := &Pool{
		workers:  workers,
		queue:    make(chan Job, queueSize),
		ctx:      ctx,
		cancel:   cancel,
		keyLocks: make(map[int64]*keyMutex),
	}
	p.wg.Add(workers)
	for i := 0; i < workers; i++ {
		go p.worker(i + 1)
	}
	return p
}

// Submit enqueues a job. Returns false if the pool is shutting down or the queue is full.
func (p *Pool) Submit(key int64, fn func(ctx context.Context)) bool {
	if fn == nil {
		return false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.closed {
		return false
	}

	select {
	case p.queue <- Job{Key: key, Fn: fn}:
		return true
	default:
		log.Printf("dispatcher queue full (workers=%d), dropping update for key=%d", p.workers, key)
		return false
	}
}

// Close stops accepting new jobs, waits for queued jobs to drain, and returns.
func (p *Pool) Close() {
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		close(p.queue)
	}
	p.mu.Unlock()
	p.wg.Wait()
	p.cancel()
}

func (p *Pool) worker(id int) {
	defer p.wg.Done()
	for job := range p.queue {
		p.runJob(id, job)
	}
}

func (p *Pool) runJob(workerID int, job Job) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("dispatcher worker-%d recovered panic (key=%d): %v", workerID, job.Key, r)
		}
	}()

	if job.Key == 0 {
		job.Fn(p.ctx)
		return
	}

	km := p.acquireKey(job.Key)
	defer p.releaseKey(job.Key, km)

	job.Fn(p.ctx)
}

func (p *Pool) acquireKey(key int64) *keyMutex {
	p.keyMu.Lock()
	km, ok := p.keyLocks[key]
	if !ok {
		km = &keyMutex{}
		p.keyLocks[key] = km
	}
	km.refs++
	p.keyMu.Unlock()

	km.mu.Lock()
	return km
}

func (p *Pool) releaseKey(key int64, km *keyMutex) {
	km.mu.Unlock()

	p.keyMu.Lock()
	km.refs--
	if km.refs == 0 {
		delete(p.keyLocks, key)
	}
	p.keyMu.Unlock()
}
