package handlers

import (
	"sync"
	"time"
)

// The service routes' budgets a minute, per calling client (its verified
// azp). core sends an erasure command per person and retries a refused one
// later (429 is retried after Retry-After, clamped to 30 s .. 15 min), so
// these are far above what it sends and only bound a stolen client secret
// used from the internet.
const (
	ErasureCallsPerMinute    = 60
	WithdrawalCallsPerMinute = 120
	// serviceRouteRetryAfter is the Retry-After of a 429, in seconds: the
	// budget is whole again within a minute.
	serviceRouteRetryAfter = 60
)

// CallerBudget counts each calling client's requests in the current minute,
// in memory only. Only a caller whose token was proven is counted, and only
// the route's own client gets that far, so the map holds one key or two.
type CallerBudget struct {
	limit int

	mu     sync.Mutex
	now    func() time.Time
	minute time.Time
	counts map[string]int
}

func newCallerBudget(limit int) *CallerBudget {
	return &CallerBudget{limit: limit, now: time.Now, counts: make(map[string]int)}
}

// SetServiceRouteClock makes b read now (tests).
func SetServiceRouteClock(b *CallerBudget, now func() time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.now = now
}

// allow counts one request of client and says whether it is within the
// minute's budget. A nil budget (a handler not built by its constructor,
// in tests) allows everything.
func (b *CallerBudget) allow(client string) bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if minute := b.now().Truncate(time.Minute); !minute.Equal(b.minute) {
		b.minute = minute
		clear(b.counts)
	}
	if b.counts[client] >= b.limit {
		return false
	}
	b.counts[client]++
	return true
}
