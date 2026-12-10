package daemon

import (
	"container/list"
	"sync"
	"time"
)

const (
	maxFailures     = 10
	failureWindow   = time.Minute
	blockDuration   = 10 * time.Minute
	maxTrackedPeers = 10_000
)

// failureLimiter blocks IPs after repeated auth failures. Its table is capped,
// evicting the least recently failed IP, so a scan from many IPs can't grow memory.
type failureLimiter struct {
	// mu guards entries and order.
	mu      sync.Mutex
	entries map[string]*list.Element
	// order holds *failEntry, least recently failed first.
	order *list.List
	limit int
}

type failEntry struct {
	ip           string
	count        int
	windowStart  time.Time
	blockedUntil time.Time
}

func newFailureLimiter(limit int) *failureLimiter {
	return &failureLimiter{entries: map[string]*list.Element{}, order: list.New(), limit: limit}
}

// blocked reports whether ip is locked out at now.
func (l *failureLimiter) blocked(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	el, ok := l.entries[ip]
	return ok && now.Before(el.Value.(*failEntry).blockedUntil)
}

// fail records an auth failure from ip at now.
func (l *failureLimiter) fail(ip string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	el, ok := l.entries[ip]
	if !ok {
		if l.order.Len() >= l.limit {
			oldest := l.order.Front()
			delete(l.entries, oldest.Value.(*failEntry).ip)
			l.order.Remove(oldest)
		}
		el = l.order.PushBack(&failEntry{ip: ip, windowStart: now})
		l.entries[ip] = el
	} else {
		l.order.MoveToBack(el)
	}
	e := el.Value.(*failEntry)
	if now.Sub(e.windowStart) > failureWindow {
		e.count, e.windowStart = 0, now
	}
	e.count++
	if e.count >= maxFailures {
		e.blockedUntil = now.Add(blockDuration)
	}
}

func (l *failureLimiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.order.Len()
}
