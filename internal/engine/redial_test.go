package engine

import (
	"context"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/anacrolix/torrent/metainfo"

	"github.com/swartznet/swartznet/internal/config"
)

// lateSeed is an address that first hangs up on every connection and only belongs
// to a real peer once start is called.
type lateSeed struct {
	l      net.Listener
	addr   *net.TCPAddr
	hungUp chan struct{}
}

func newLateSeed(t *testing.T) *lateSeed {
	t.Helper()
	// The seed needs the same number on UDP later. Stay below the ports the system
	// hands out, or another process can take it in between.
	for range 50 {
		addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: retryPortMin + rand.IntN(retryPortMax-retryPortMin)}
		u, err := net.ListenPacket("udp4", addr.String())
		if err != nil {
			continue
		}
		_ = u.Close()
		l, err := net.ListenTCP("tcp4", addr)
		if err != nil {
			continue
		}
		s := &lateSeed{l: l, addr: addr, hungUp: make(chan struct{}, 16)}
		t.Cleanup(func() { _ = l.Close() })
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				_ = c.Close()
				s.hungUp <- struct{}{}
			}
		}()
		return s
	}
	t.Fatal("no free port")
	return nil
}

// start waits until h has lost its first dial, then puts a seed of mi at the address.
func (s *lateSeed) start(t *testing.T, h *Handle, mi *metainfo.MetaInfo, content string) {
	t.Helper()
	<-s.hungUp
	eventually(t, 10*time.Second, "the first dial to be given up", func() bool {
		return h.T.Stats().HalfOpenPeers == 0
	})
	_ = s.l.Close()
	seed, err := New(context.Background(), config.Config{
		DataDir: filepath.Join(t.TempDir(), "data"), ListenHost: "127.0.0.1", ListenPort: s.addr.Port,
		DisableIPv6: true, DisableDHT: true, DisablePortForwarding: true, Seed: true, IndexRescanInterval: time.Hour,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = seed.Close() })
	if _, err := seed.AddTorrentMetaInfoSeedFrom(mi, content); err != nil {
		t.Fatal(err)
	}
}

// The first dial after closing an early connection can fail, and the library then
// forgets the peer. redial must try again.
func TestRedialSurvivesALostDial(t *testing.T) {
	leech, _ := seedEngine(t, time.Hour)
	mi, content := multiTorrent(t, "redial", false)
	h := addMeta(t, leech, mi)
	s := newLateSeed(t)
	go leech.redial(h, s.addr)
	s.start(t, h, mi, content)
	eventually(t, 25*time.Second, "the peer to be reached by a later dial", func() bool {
		return len(h.T.PeerConns()) > 0
	})
}

// The peer named in a magnet can still be starting when we first dial it.
func TestMagnetHintIsDialedAgain(t *testing.T) {
	leech, _ := seedEngine(t, time.Hour)
	mi, content := multiTorrent(t, "hint", false)
	s := newLateSeed(t)
	h, err := leech.AddMagnet("magnet:?xt=urn:btih:" + mi.HashInfoBytes().HexString() + "&x.pe=" + s.addr.String())
	if err != nil {
		t.Fatal(err)
	}
	s.start(t, h, mi, content)
	eventually(t, 25*time.Second, "the metadata from a later dial", func() bool { return h.T.Info() != nil })
}
