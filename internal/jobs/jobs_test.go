package jobs

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestBackoff(t *testing.T) {
	cases := map[int]time.Duration{
		0: 10 * time.Second, 1: 10 * time.Second, 2: 20 * time.Second, 3: 40 * time.Second,
		9: 2560 * time.Second, 10: time.Hour, 50: time.Hour,
	}
	for attempt, want := range cases {
		if got := Backoff(attempt); got != want {
			t.Errorf("Backoff(%d) = %v, want %v", attempt, got, want)
		}
	}
}

func TestPermanent(t *testing.T) {
	base := errors.New("bad payload")
	err := fmt.Errorf("handler: %w", Permanent(base))
	if !IsPermanent(err) {
		t.Error("wrapped permanent error not detected")
	}
	if !errors.Is(err, base) {
		t.Error("permanent error must unwrap to its cause")
	}
	if IsPermanent(base) || Permanent(nil) != nil {
		t.Error("plain errors are not permanent; Permanent(nil) is nil")
	}
}

func TestSeconds(t *testing.T) {
	cases := map[time.Duration]int32{0: 0, -time.Second: 0, time.Millisecond: 1, time.Second: 1, 1500 * time.Millisecond: 2}
	for d, want := range cases {
		if got := seconds(d); got != want {
			t.Errorf("seconds(%v) = %d, want %d", d, got, want)
		}
	}
}

func TestKindPattern(t *testing.T) {
	for _, ok := range []string{"ingest.start", "report.export.excel"} {
		if !kindPattern.MatchString(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"ingest", "Ingest.start", "ingest.", ".start", "ingest start"} {
		if kindPattern.MatchString(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}
