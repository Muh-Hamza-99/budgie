package sendqueue

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestQueueStrictSequentialAndJitterBounds(t *testing.T) {
	q := New(20*time.Millisecond, 40*time.Millisecond, 16)
	defer q.Close()

	var (
		mu    sync.Mutex
		order []int
		times []time.Time
		wg    sync.WaitGroup
	)

	for i := 0; i < 4; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := q.Submit(context.Background(), func(context.Context) error {
				mu.Lock()
				order = append(order, idx)
				times = append(times, time.Now())
				mu.Unlock()
				return nil
			})
			if err != nil {
				t.Errorf("Submit %d: %v", idx, err)
			}
		}()
	}
	wg.Wait()

	if len(order) != 4 {
		t.Fatalf("executed %d jobs, want 4", len(order))
	}
	for i := 1; i < len(times); i++ {
		gap := times[i].Sub(times[i-1])
		if gap < 15*time.Millisecond {
			t.Fatalf("gap %d too small (%v), expected >=20ms jitter", i, gap)
		}
	}
}
