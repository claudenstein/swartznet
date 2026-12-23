package engine

import (
	"context"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/swartznet/swartznet/internal/config"
)

// The first dial after closing an early connection can fail, and the library then
// forgets the peer. redial must try again: here the address first hangs up on every
// connection, and only later belongs to a real peer.
func TestRedialSurvivesALostDial(t *testing.T) {
	leech, _ := seedEngine(t, time.Hour)
	mi, content := multiTorrent(t, "redial", false)
	h := addMeta(t, leech, mi)

	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().(*net.TCPAddr)
	hungUp := make(chan struct{}, 16)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
			hungUp <- struct{}{}
		}
	}()
	go leech.redial(h, addr)
	<-hungUp
	eventually(t, 10*time.Second, "the first dial to be given up", func() bool {
		return h.T.Stats().HalfOpenPeers == 0
	})
	_ = l.Close()

	seed, err := New(context.Background(), config.Config{
		DataDir: filepath.Join(t.TempDir(), "data"), ListenHost: "127.0.0.1", ListenPort: addr.Port,
		DisableIPv6: true, DisableDHT: true, DisablePortForwarding: true, Seed: true, IndexRescanInterval: time.Hour,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = seed.Close() })
	if _, err := seed.AddTorrentMetaInfoSeedFrom(mi, content); err != nil {
		t.Fatal(err)
	}
	eventually(t, 25*time.Second, "the peer to be reached by a later dial", func() bool {
		return len(h.T.PeerConns()) > 0
	})
}
