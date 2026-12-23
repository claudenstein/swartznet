package daemon

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/swartznet/swartznet/internal/admission"
	"github.com/swartznet/swartznet/internal/dhtindex"
	"github.com/swartznet/swartznet/internal/identity"
)

// Four real nodes: three endorse a publisher from their trust lists, the fourth
// knows those three through its seeds.json and ends up admitting the publisher.
func TestEndorsementsAdmitPublisherEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("four real engines; run without -short")
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	start := func(name string, endorse bool, seeds []string) *Daemon {
		t.Helper()
		cfg := testConfig(t)
		root := filepath.Join(t.TempDir(), name)
		cfg.DataDir, cfg.IdentityPath = filepath.Join(root, "data"), filepath.Join(root, "identity.key")
		cfg.TrustPath, cfg.SeedListPath = filepath.Join(root, "trust.json"), filepath.Join(root, "seeds.json")
		cfg.ReputationPath, cfg.BloomPath = filepath.Join(root, "reputation.json"), filepath.Join(root, "known.bloom")
		cfg.Regtest, cfg.EndorseTrusted = true, endorse
		if _, err := identity.Load(cfg.IdentityPath, true); err != nil {
			t.Fatal(err)
		}
		if seeds != nil {
			var list []map[string]string
			for _, s := range seeds {
				list = append(list, map[string]string{"pubkey": s, "label": "seed"})
			}
			raw, _ := json.Marshal(map[string]any{"version": 1, "seeds": list})
			if err := os.WriteFile(cfg.SeedListPath, raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		d, err := New(context.Background(), Options{Cfg: cfg, Log: quiet})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.Close() })
		return d
	}
	target, silent := [32]byte{7: 9}, [32]byte{7: 10}
	var seeds []string
	var endorsers []*Daemon
	for _, name := range []string{"a", "b", "c"} {
		d := start(name, true, nil)
		if err := d.Eng.TrustStore().Add(hex.EncodeToString(target[:]), "t"); err != nil {
			t.Fatal(err)
		}
		endorsers, seeds = append(endorsers, d), append(seeds, d.Identity.PublicKeyHex())
	}
	// This one trusts another key but did not opt in, so nobody hears of it.
	private := start("p", false, nil)
	if err := private.Eng.TrustStore().Add(hex.EncodeToString(silent[:]), "s"); err != nil {
		t.Fatal(err)
	}
	seeds = append(seeds, private.Identity.PublicKeyHex())

	judge := start("judge", false, seeds)
	if judge.admission.AnchorCount() != 4 {
		t.Fatalf("anchors = %d", judge.admission.AnchorCount())
	}
	rv := [20]byte{0x5a, 2}
	if _, err := judge.Eng.AddRendezvous(rv, false); err != nil {
		t.Fatal(err)
	}
	for _, d := range append(endorsers, private) {
		if _, err := d.Eng.AddRendezvous(rv, false); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Eng.AddTrustedPeerEngine(rv, judge.Eng); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(20 * time.Second)
	for !judge.admission.IsAdmitted(target) || judge.Eng.SwarmSearch().CapablePeerCount() < 4 {
		if time.Now().After(deadline) {
			t.Fatalf("admitted=%v peers=%d", judge.admission.IsAdmitted(target), judge.Eng.SwarmSearch().CapablePeerCount())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if judge.admission.IsAdmitted(silent) || judge.admission.IsPending(silent) {
		t.Fatal("a trust list left a node that did not opt in")
	}
}

type seededView map[[32]byte]bool

func (s seededView) IsSeeded(k [32]byte) bool  { return s[k] }
func (seededView) Score([32]byte) float64      { return 0.5 }
func (seededView) MarkSeeded([32]byte, string) {}

// Admitted publishers join the DHT lookup set; two endorsers are not enough.
func TestAdmissionBridgeFeedsLookup(t *testing.T) {
	a, b, c, target := [32]byte{1}, [32]byte{2}, [32]byte{3}, [32]byte{9}
	adm, err := admission.NewEngine(admission.DefaultPolicy(), seededView{a: true, b: true, c: true}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	l := dhtindex.NewLookup(nil)
	br := &admissionBridge{adm: adm, lookup: l, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	has := func() bool {
		for _, i := range l.Indexers() {
			if i.PubKey == target {
				return true
			}
		}
		return false
	}
	now := time.Now().Unix()
	for i, e := range [][32]byte{a, b, c} {
		if has() {
			t.Fatalf("admitted with %d endorsers", i)
		}
		br.NoteEndorsements(e, now, [][32]byte{target})
	}
	if !has() {
		t.Fatal("the admitted publisher is not queried")
	}
}
