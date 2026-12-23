package engine

import (
	"testing"

	"github.com/anacrolix/torrent"
)

// The tracker must resolve a peer to a LIVE conn: after the newest of two conns
// to one address closes, get() used to keep returning the dead one while the
// older live conn was unreachable.
func TestPeerTrackerRemoveNewestKeepsLiveConn(t *testing.T) {
	pt := newPeerTracker()
	a, b := new(torrent.PeerConn), new(torrent.PeerConn)
	pt.add("1.2.3.4:5", a)
	pt.add("1.2.3.4:5", b)
	if last := pt.remove("1.2.3.4:5", b); last {
		t.Fatal("one conn is still live: last must be false")
	}
	if got := pt.get("1.2.3.4:5"); got != a {
		t.Fatalf("get returned %p, want the live older conn %p", got, a)
	}
	if last := pt.remove("1.2.3.4:5", a); !last {
		t.Fatal("removing the final conn must report last")
	}
	if pt.get("1.2.3.4:5") != nil {
		t.Fatal("peer still resolvable after its last conn closed")
	}
}

func TestPeerTrackerRemoveOlderKeepsNewest(t *testing.T) {
	pt := newPeerTracker()
	a, b := new(torrent.PeerConn), new(torrent.PeerConn)
	pt.add("x", a)
	pt.add("x", b)
	if last := pt.remove("x", a); last {
		t.Fatal("last must be false")
	}
	if got := pt.get("x"); got != b {
		t.Fatalf("get = %p, want newest %p", got, b)
	}
}

func TestPeerTrackerRemoveUnknownIsNoop(t *testing.T) {
	pt := newPeerTracker()
	a := new(torrent.PeerConn)
	pt.add("x", a)
	if last := pt.remove("x", new(torrent.PeerConn)); last {
		t.Fatal("removing an untracked conn must not report last")
	}
	if last := pt.remove("nobody", a); last {
		t.Fatal("unknown addr must not report last")
	}
	if pt.get("x") != a {
		t.Fatal("tracked conn disturbed")
	}
}
