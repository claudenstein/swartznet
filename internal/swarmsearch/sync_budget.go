package swarmsearch

import (
	"sync"
	"time"
)

// DefaultSyncBytesPerHour is how many bytes of sync_records one host may move
// with us per hour, both directions together, across all its connections.
const DefaultSyncBytesPerHour = 10 << 20

// maxBudgetHosts bounds the per-host map; past it the oldest window is dropped.
// Whoever controls enough hosts to force that already has far more allowance.
const maxBudgetHosts = 8192

type hourUse struct {
	start time.Time
	used  int
}

// byteBudget counts bytes per host in one-hour windows. It is not forgotten on
// disconnect: reconnecting must not buy a new allowance.
type byteBudget struct {
	mu    sync.Mutex
	limit int // <= 0: unlimited
	hosts map[string]*hourUse
}

func newByteBudget(limit int) *byteBudget {
	return &byteBudget{limit: limit, hosts: make(map[string]*hourUse)}
}

// SetSyncBytesPerHour changes the per-host sync_records allowance (<= 0: none).
func (p *Protocol) SetSyncBytesPerHour(n int) {
	p.syncBytes.mu.Lock()
	p.syncBytes.limit = n
	p.syncBytes.mu.Unlock()
}

// makeRoom drops every finished window, or the oldest one if all are live.
func (b *byteBudget) makeRoom(now time.Time) {
	oldest, at := "", now.Add(time.Hour)
	for h, o := range b.hosts {
		if now.Sub(o.start) >= time.Hour {
			delete(b.hosts, h)
		} else if o.start.Before(at) {
			oldest, at = h, o.start
		}
	}
	if len(b.hosts) >= maxBudgetHosts {
		delete(b.hosts, oldest)
	}
}

// take charges n bytes to host, or reports false (charging nothing) when they do
// not fit. take(host, now, 0) asks whether anything is left.
func (b *byteBudget) take(host string, now time.Time, n int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.limit <= 0 {
		return true
	}
	u := b.hosts[host]
	if u == nil {
		if n == 0 {
			return true
		}
		if len(b.hosts) >= maxBudgetHosts {
			b.makeRoom(now)
		}
		u = &hourUse{start: now}
		b.hosts[host] = u
	}
	if now.Sub(u.start) >= time.Hour {
		u.start, u.used = now, 0
	}
	if n == 0 {
		return u.used < b.limit
	}
	if u.used+n > b.limit {
		return false
	}
	u.used += n
	return true
}
