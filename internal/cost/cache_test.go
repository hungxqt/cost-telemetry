package cost

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCacheComputesOnceAndEvicts(t *testing.T) {
	c := NewCache(2)
	var calls atomic.Int32
	slow := func(context.Context) (any, error) {
		calls.Add(1)
		time.Sleep(20 * time.Millisecond)
		return "v", nil
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if v, err := c.get(context.Background(), "a", slow); err != nil || v != "v" {
				t.Errorf("get = %v, %v", v, err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Errorf("concurrent misses computed %d times", calls.Load())
	}
	_, _ = c.get(context.Background(), "b", slow)
	_, _ = c.get(context.Background(), "a", slow) // a is now the most recent
	_, _ = c.get(context.Background(), "c", slow) // evicts b
	_, _ = c.get(context.Background(), "b", slow)
	if calls.Load() != 4 {
		t.Errorf("calls = %d, want 4 (a, b, c, b again)", calls.Load())
	}
	if _, err := c.get(context.Background(), "e", func(context.Context) (any, error) { return nil, errors.New("boom") }); err == nil {
		t.Error("errors are returned")
	}
	if _, err := c.get(context.Background(), "e", func(context.Context) (any, error) { return "ok", nil }); err != nil {
		t.Error("errors are not cached")
	}
	if hits, misses := c.Stats(); hits == 0 || misses == 0 {
		t.Errorf("stats = %d hits, %d misses", hits, misses)
	}
}

func TestCacheExpires(t *testing.T) {
	c := &Cache{MaxAge: time.Millisecond}
	n := 0
	f := func(context.Context) (any, error) { n++; return n, nil }
	_, _ = c.get(context.Background(), "k", f)
	time.Sleep(5 * time.Millisecond)
	if v, _ := c.get(context.Background(), "k", f); v != 2 {
		t.Errorf("expired entry served: %v", v)
	}
}
