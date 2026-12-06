package daemon

import (
	"net/netip"
	"testing"
	"time"
)

func TestFailureLimiterBlocksAfterTenInAMinute(t *testing.T) {
	t.Parallel()
	l := newFailureLimiter(maxTrackedPeers)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range maxFailures - 1 {
		l.fail("1.2.3.4", now.Add(time.Duration(i)*time.Second))
	}
	if l.blocked("1.2.3.4", now.Add(10*time.Second)) {
		t.Fatal("blocked after 9 failures")
	}
	l.fail("1.2.3.4", now.Add(10*time.Second))
	if !l.blocked("1.2.3.4", now.Add(11*time.Second)) {
		t.Fatal("not blocked after 10 failures")
	}
	if l.blocked("5.6.7.8", now.Add(11*time.Second)) {
		t.Fatal("another IP is blocked")
	}
	if !l.blocked("1.2.3.4", now.Add(10*time.Second+blockDuration-time.Second)) {
		t.Fatal("block ended early")
	}
	if l.blocked("1.2.3.4", now.Add(10*time.Second+blockDuration)) {
		t.Fatal("block lasted past 10 minutes")
	}
}

func TestFailureLimiterWindowResets(t *testing.T) {
	t.Parallel()
	l := newFailureLimiter(maxTrackedPeers)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 2 * maxFailures {
		// One failure every 7 s: never 10 within one minute.
		l.fail("1.2.3.4", now.Add(time.Duration(i)*7*time.Second))
	}
	if l.blocked("1.2.3.4", now.Add(140*time.Second)) {
		t.Fatal("blocked although failures were spread out")
	}
}

func TestFailureLimiterTableIsCapped(t *testing.T) {
	t.Parallel()
	l := newFailureLimiter(maxTrackedPeers)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	addr := netip.MustParseAddr("10.0.0.0")
	for range 3 * maxTrackedPeers {
		l.fail(addr.String(), now)
		addr = addr.Next()
	}
	if n := l.size(); n != maxTrackedPeers {
		t.Fatalf("table size = %d, want %d", n, maxTrackedPeers)
	}
}
