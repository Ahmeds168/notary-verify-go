package ratelimit

import (
	"testing"
	"time"
)

func TestBurstThenRefill(t *testing.T) {
	now := time.Unix(0, 0)
	l := New(2, 3) // 2 per second, burst 3
	l.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if !l.Allow("ip") {
			t.Fatalf("request %d should pass (burst)", i)
		}
	}
	if l.Allow("ip") {
		t.Fatal("4th request should be limited")
	}
	if !l.Allow("other-ip") {
		t.Fatal("other clients have their own bucket")
	}
	now = now.Add(500 * time.Millisecond) // refills one token
	if !l.Allow("ip") || l.Allow("ip") {
		t.Fatal("exactly one token should have refilled")
	}
}

func TestCleanupDropsIdleKeys(t *testing.T) {
	now := time.Unix(0, 0)
	l := New(1, 2)
	l.now = func() time.Time { return now }
	l.Allow("a")
	now = now.Add(time.Minute)
	l.Allow("b")
	if n := l.Cleanup(); n != 1 {
		t.Fatalf("cleaned %d, want 1", n)
	}
}
