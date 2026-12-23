package swarmsearch

import (
	"context"
	"errors"
	"math/rand/v2"
	"sort"
	"time"

	"github.com/swartznet/swartznet/contracts/ltepwire"
)

// ErrSyncEnded: the peer ended the session before it completed (busy, aborted,
// or disconnected).
var ErrSyncEnded = errors.New("swarmsearch: sync ended by the peer")

// SyncInitiatorOptions tunes RunSyncInitiator. One session runs at a time.
type SyncInitiatorOptions struct {
	Tick     time.Duration // how often to look for a peer due for a sync
	Cooldown time.Duration // minimum time between two syncs with one host
	Timeout  time.Duration // bound on one whole session
	Linger   time.Duration // wait before sync_end, see SyncWithPeer
}

// DefaultSyncInitiatorOptions are the production timings (SPEC: at most one
// initiation per peer per 5 minutes).
func DefaultSyncInitiatorOptions() SyncInitiatorOptions {
	return SyncInitiatorOptions{Tick: 30 * time.Second, Cooldown: 5 * time.Minute, Timeout: time.Minute, Linger: time.Second}
}

// RegtestSyncInitiatorOptions are accelerated timings for test networks.
func RegtestSyncInitiatorOptions() SyncInitiatorOptions {
	return SyncInitiatorOptions{Tick: 250 * time.Millisecond, Cooldown: 3 * time.Second, Timeout: 20 * time.Second, Linger: 250 * time.Millisecond}
}

// syncWindows are the record ages asked for, widest first. A difference too large
// for the symbol budget ends partial; the next sync with that host then narrows
// to the next window. 0 = every record.
var syncWindows = []time.Duration{0, 7 * 24 * time.Hour, 24 * time.Hour, time.Hour}

type syncHostState struct {
	last   time.Time
	window int
	ok     bool // a sync with this host completed before
}

// RunSyncInitiator periodically reconciles our records with capable peers until
// ctx ends. State is per host (netGroup), so reconnecting does not reset the
// cooldown.
func (p *Protocol) RunSyncInitiator(ctx context.Context, src RecordSource, o SyncInitiatorOptions) {
	hosts := make(map[string]*syncHostState)
	tick := time.NewTicker(o.Tick)
	defer tick.Stop()
	// Turns alternate between hosts that completed a sync before and any host.
	// Otherwise a stream of fresh hosts that never answer (each costing a whole
	// Timeout) would always go first and honest peers would never get a turn.
	proven := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.done:
			return
		case <-tick.C:
		}
		now := time.Now()
		for h, st := range hosts { // bounded: forget hosts long past their cooldown
			if now.Sub(st.last) > 12*o.Cooldown {
				delete(hosts, h)
			}
		}
		proven = !proven
		addr := p.nextSyncPeer(hosts, now, o.Cooldown, proven)
		if addr == "" && proven {
			addr = p.nextSyncPeer(hosts, now, o.Cooldown, false)
		}
		if addr == "" {
			continue
		}
		st := hosts[netGroup(addr)]
		if st == nil {
			st = &syncHostState{}
			hosts[netGroup(addr)] = st
		}
		st.last = now // before the attempt: a failing peer is not retried in a loop
		filter := ltepwire.SyncFilter{}
		if w := syncWindows[st.window]; w > 0 {
			filter.Since = now.Add(-w).Unix()
		}
		sctx, cancel := context.WithTimeout(ctx, o.Timeout)
		partial, err := p.SyncWithPeer(sctx, addr, filter, src, o.Linger)
		cancel()
		if err != nil {
			p.log.Debug("swarmsearch.sync_failed", "err", err)
			continue
		}
		st.ok = true
		if partial && st.window < len(syncWindows)-1 {
			st.window++
		} else if !partial && st.window > 0 {
			st.window-- // the recent part agrees now; widen again
		}
	}
}

// nextSyncPeer picks the capable peer whose host was synced longest ago (never
// first, in random order), or "" when none is due. provenOnly considers only
// hosts that completed a sync before.
func (p *Protocol) nextSyncPeer(hosts map[string]*syncHostState, now time.Time, cooldown time.Duration, provenOnly bool) string {
	p.mu.Lock()
	var due []string
	for addr, ps := range p.peers {
		if ps.Supported && ps.announced && ps.token.valid() && ps.Services.Has(ltepwire.BitSetReconciliation) {
			if !p.syncBytes.take(netGroup(addr), p.now(), 0) {
				continue // hourly volume with this host is spent
			}
			if st := hosts[netGroup(addr)]; !provenOnly || (st != nil && st.ok) {
				due = append(due, addr)
			}
		}
	}
	p.mu.Unlock()
	lastOf := func(addr string) time.Time {
		if st := hosts[netGroup(addr)]; st != nil {
			return st.last
		}
		return time.Time{}
	}
	rand.Shuffle(len(due), func(i, j int) { due[i], due[j] = due[j], due[i] })
	sort.SliceStable(due, func(i, j int) bool { return lastOf(due[i]).Before(lastOf(due[j])) })
	for _, addr := range due {
		if now.Sub(lastOf(addr)) >= cooldown && !p.ban.IsBanned(addr) {
			return addr
		}
	}
	return ""
}

// SyncWithPeer runs one reconciliation as the initiator: received records go to
// the RecordSink and the ones the peer lacks are pushed to it. partial reports
// that the difference was larger than the symbol budget. linger delays sync_end
// after the last record, because a receiver dispatches frames concurrently and
// an end overtaking our push would make it drop the pushed records.
func (p *Protocol) SyncWithPeer(ctx context.Context, addr string, filter ltepwire.SyncFilter, src RecordSource, linger time.Duration) (partial bool, err error) {
	recs, err := src.LocalRecords(filter)
	if err != nil {
		return false, err
	}
	sess, err := p.StartSync(addr, filter, recs)
	if err != nil {
		return false, err
	}
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for !sess.Settled() {
		// Released (peer's sync_end, disconnect, protocol error) or reaped.
		if p.lookupSyncSession(addr, sess.TxID()) != sess {
			if sess.Settled() {
				return sess.Partial(), nil
			}
			if sess.EndStatus() == ltepwire.SyncStatusLimitExceeded {
				return true, nil // some records came through; ask for less next time
			}
			return false, ErrSyncEnded
		}
		select {
		case <-ctx.Done():
			_ = p.CloseSync(addr, sess, ltepwire.SyncStatusAborted)
			return false, ctx.Err()
		case <-poll.C:
		}
	}
	select {
	case <-ctx.Done():
	case <-time.After(linger):
	}
	partial = sess.Partial()
	status := ltepwire.SyncStatusConverged
	if partial {
		status = ltepwire.SyncStatusLimitExceeded
	}
	return partial, p.CloseSync(addr, sess, status)
}
