package domain

import (
	"testing"
	"time"
)

func TestBackoffGrowsAndIsCapped(t *testing.T) {
	const base, max = time.Second, 8 * time.Second
	for attempt, ceiling := range map[int]time.Duration{1: base, 2: 2 * base, 3: 4 * base, 4: max, 60: max} {
		var longest time.Duration
		for range 1000 {
			d := Backoff(attempt, base, max)
			if d <= 0 || d > ceiling+time.Millisecond {
				t.Fatalf("attempt %d: %v outside (0, %v]", attempt, d, ceiling)
			}
			longest = d.Truncate(0)
			if longest > ceiling/2 {
				break
			}
		}
		if longest <= ceiling/2 {
			t.Errorf("attempt %d never waited more than half of %v", attempt, ceiling)
		}
	}
}

func TestBackoffHasJitter(t *testing.T) {
	seen := map[time.Duration]bool{}
	for range 100 {
		seen[Backoff(5, time.Second, time.Minute)] = true
	}
	if len(seen) < 50 {
		t.Errorf("only %d distinct delays in 100", len(seen))
	}
}
