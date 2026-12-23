package engine

import (
	"time"

	"github.com/anacrolix/torrent"
)

// Two peers that both have a whole torrent have nothing to transfer, so the library
// drops the connection at once. Search needs it: a finished download would lose
// every peer it can ask, and two nodes that finish together would never meet. The
// library's rule is therefore off, and this one closes such connections unless the
// peer speaks sn_search. When the torrent's slots are full the library still
// replaces the kept ones first, because it counts them as useless.
const mutualSweepEvery = 5 * time.Second

func (e *Engine) runMutualSweep() {
	tick := time.NewTicker(mutualSweepEvery)
	defer tick.Stop()
	// Connections found idle in the previous round. One round of grace lets a new
	// connection finish its extension handshake.
	idle := map[*torrent.PeerConn]bool{}
	for {
		select {
		case <-e.bgCtx.Done():
			return
		case <-tick.C:
			idle = e.sweepMutual(idle)
		}
	}
}

// sweepMutual closes the mutually complete connections without sn_search that were
// already idle before, and returns the ones seen for the first time.
func (e *Engine) sweepMutual(before map[*torrent.PeerConn]bool) map[*torrent.PeerConn]bool {
	e.mu.Lock()
	handles := make([]*Handle, 0, len(e.handles))
	for _, h := range e.handles {
		handles = append(handles, h)
	}
	e.mu.Unlock()
	now := map[*torrent.PeerConn]bool{}
	for _, h := range handles {
		if h.T.Info() == nil || !h.T.Complete().Bool() {
			continue
		}
		for _, pc := range h.T.PeerConns() {
			if e.swarmPeers.has(pc) && e.swarm.PeerCapable(pc.RemoteAddr.String()) {
				continue
			}
			if int(pc.PeerPieces().GetCardinality()) < h.T.NumPieces() {
				continue
			}
			if before[pc] {
				_ = pc.Close()
			} else {
				now[pc] = true
			}
		}
	}
	return now
}
