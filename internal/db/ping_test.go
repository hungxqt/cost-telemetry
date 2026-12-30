package db

import (
	"context"
	"errors"
	"testing"
	"time"
)

type flakyPinger struct {
	failures int
	calls    int
}

func (p *flakyPinger) Ping(context.Context) error {
	p.calls++
	if p.calls <= p.failures {
		return errors.New("dial tcp 10.61.0.3:5432: i/o timeout")
	}
	return nil
}

func TestPingUntilRetriesWhileTheNetworkComesUp(t *testing.T) {
	p := &flakyPinger{failures: 2}
	if err := pingUntil(context.Background(), p, time.Second, time.Millisecond); err != nil {
		t.Fatalf("pingUntil: %v", err)
	}
	if p.calls != 3 {
		t.Fatalf("calls = %d, want 3", p.calls)
	}
}

func TestPingUntilGivesUpAfterTheWait(t *testing.T) {
	p := &flakyPinger{failures: 1 << 30}
	start := time.Now()
	if err := pingUntil(context.Background(), p, 50*time.Millisecond, 10*time.Millisecond); err == nil {
		t.Fatal("pingUntil succeeded against a database that never answers")
	}
	if time.Since(start) > time.Second {
		t.Fatalf("pingUntil kept trying for %s", time.Since(start))
	}
}

func TestPingUntilWithoutWaitTriesOnce(t *testing.T) {
	p := &flakyPinger{failures: 1}
	if err := pingUntil(context.Background(), p, 0, time.Millisecond); err == nil {
		t.Fatal("pingUntil retried without a wait")
	}
	if p.calls != 1 {
		t.Fatalf("calls = %d, want 1", p.calls)
	}
}
