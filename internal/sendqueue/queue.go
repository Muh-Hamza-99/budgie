package sendqueue

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// ErrQueueClosed is returned when submitting to a stopped queue.
var ErrQueueClosed = errors.New("sendqueue: queue closed")

type job struct {
	ctx context.Context
	fn  func(context.Context) error
	res chan error
}

// Queue enforces strictly sequential outbound message dispatch with randomized human-like jitter
// between consecutive sends to reduce WhatsApp rate-limit / ban risk.
type Queue struct {
	minJitter time.Duration
	maxJitter time.Duration

	jobs   chan job
	depth  atomic.Int64
	closed atomic.Bool
	wg     sync.WaitGroup
	stopCh chan struct{}
}

func New(minJitter, maxJitter time.Duration, capacity int) *Queue {
	if capacity <= 0 {
		capacity = 64
	}
	if maxJitter < minJitter {
		maxJitter = minJitter
	}
	q := &Queue{
		minJitter: minJitter,
		maxJitter: maxJitter,
		jobs:      make(chan job, capacity),
		stopCh:    make(chan struct{}),
	}
	q.wg.Add(1)
	go q.worker()
	return q
}

// Submit enqueues an outbound send action and waits until it finishes or ctx cancels.
func (q *Queue) Submit(ctx context.Context, fn func(context.Context) error) error {
	if q.closed.Load() {
		return ErrQueueClosed
	}
	j := job{
		ctx: ctx,
		fn:  fn,
		res: make(chan error, 1),
	}
	q.depth.Add(1)
	select {
	case q.jobs <- j:
	case <-q.stopCh:
		q.depth.Add(-1)
		return ErrQueueClosed
	case <-ctx.Done():
		q.depth.Add(-1)
		return ctx.Err()
	}

	select {
	case err := <-j.res:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Depth returns the current number of queued/in-flight sends.
func (q *Queue) Depth() int {
	return int(q.depth.Load())
}

// Close stops accepting new jobs and waits for the worker to drain/exit.
func (q *Queue) Close() {
	if q.closed.CompareAndSwap(false, true) {
		close(q.stopCh)
	}
	q.wg.Wait()
}

func (q *Queue) worker() {
	defer q.wg.Done()
	var lastSend time.Time

	for {
		select {
		case j := <-q.jobs:
			if !lastSend.IsZero() && q.maxJitter > 0 {
				wait := q.randomJitter() - time.Since(lastSend)
				if wait > 0 {
					select {
					case <-time.After(wait):
					case <-j.ctx.Done():
						q.depth.Add(-1)
						j.res <- j.ctx.Err()
						continue
					case <-q.stopCh:
						q.depth.Add(-1)
						j.res <- ErrQueueClosed
						return
					}
				}
			}
			var err error
			if j.ctx.Err() != nil {
				err = j.ctx.Err()
			} else {
				err = j.fn(j.ctx)
				lastSend = time.Now()
			}
			q.depth.Add(-1)
			j.res <- err
		case <-q.stopCh:
			return
		}
	}
}

func (q *Queue) randomJitter() time.Duration {
	span := q.maxJitter - q.minJitter
	if span <= 0 {
		return q.minJitter
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	off := time.Duration(binary.BigEndian.Uint64(b[:]) % uint64(span))
	return q.minJitter + off
}
