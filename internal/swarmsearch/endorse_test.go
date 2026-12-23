package swarmsearch

import (
	"crypto/ed25519"
	"testing"
	"time"

	"github.com/swartznet/swartznet/contracts/ltepwire"
)

type gotStatement struct {
	endorser [32]byte
	at       int64
	cands    [][32]byte
}
type endorseRecorder chan gotStatement

func (r endorseRecorder) NoteEndorsements(e [32]byte, at int64, c [][32]byte) {
	r <- gotStatement{e, at, c}
}

func endorsePeer(t *testing.T) (*Protocol, endorseRecorder) {
	t.Helper()
	p := New(testLog())
	t.Cleanup(p.Close)
	rec := make(endorseRecorder, 8)
	p.SetEndorsementSink(rec)
	p.NotePeerAdded("1.1.1.1:1")
	return p, rec
}

func announceFrame(t *testing.T, priv ed25519.PrivateKey, at int64, change func(*ltepwire.PeerAnnounce), keys ...[32]byte) []byte {
	t.Helper()
	pa := ltepwire.PeerAnnounce{Services: 1}
	for _, k := range keys {
		pa.Endorsed = append(pa.Endorsed, append([]byte(nil), k[:]...))
	}
	if err := ltepwire.SignEndorsements(&pa, priv, at); err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(&pa)
	}
	f, err := ltepwire.EncodePeerAnnounce(pa)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// Only a signed, dated list reaches the sink. Unsigned (older nodes) and stale
// lists are dropped without a charge; a forged one is charged.
func TestEndorsementListChecks(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	self, now := [32]byte(pub), time.Now().Unix()
	c1, c2 := [32]byte{1}, [32]byte{2}
	for _, tc := range []struct {
		name    string
		at      int64
		change  func(*ltepwire.PeerAnnounce)
		reaches bool
		charge  int
	}{
		{"signed", now, nil, true, 0},
		{"unsigned", now, func(p *ltepwire.PeerAnnounce) { p.EndorsedSig, p.EndorsedAt = nil, 0 }, false, 0},
		{"forged", now, func(p *ltepwire.PeerAnnounce) { p.Endorsed[0][0] ^= 1 }, false, ScoreBadRecordSig},
		{"other key", now, func(p *ltepwire.PeerAnnounce) { p.Pk[0] ^= 1 }, false, ScoreBadRecordSig},
		{"stale", now - int64(MaxEndorsementAge/time.Second) - 60, nil, false, 0},
		{"future", now + int64(MaxRecordFutureSkew/time.Second) + 60, nil, false, 0},
	} {
		p, rec := endorsePeer(t)
		// The zero key and a self-endorsement are signed too, but never passed on.
		p.HandleMessage("1.1.1.1:1", announceFrame(t, priv, tc.at, tc.change, c1, [32]byte{}, self, c2), nil)
		select {
		case g := <-rec:
			if !tc.reaches || g.endorser != self || g.at != tc.at || len(g.cands) != 2 || g.cands[0] != c1 || g.cands[1] != c2 {
				t.Errorf("%s: sink got %+v", tc.name, g)
			}
		default:
			if tc.reaches {
				t.Errorf("%s: did not reach the sink", tc.name)
			}
		}
		if s := p.ban.Score("1.1.1.1:1"); s != tc.charge {
			t.Errorf("%s: score %d, want %d", tc.name, s, tc.charge)
		}
	}
}

// What we send verifies at the other end, is capped, and is only sent under the
// key we announce.
func TestEndorsementSource(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	_, other, _ := ed25519.GenerateKey(nil)
	announced := append([]byte(nil), pub...)
	many := make([][32]byte, 15)
	for i := range many {
		many[i][0] = byte(i + 1)
	}
	for _, tc := range []struct {
		name string
		pk   []byte
		priv ed25519.PrivateKey
		keys [][32]byte
		want int // -1: nothing attached
	}{
		{"capped", announced, priv, many, ltepwire.MaxEndorsedPerAnnounce},
		{"not publishing", nil, priv, many, ltepwire.MaxEndorsedPerAnnounce},
		{"empty", announced, priv, nil, 0},
		{"foreign key", announced, other, many, -1},
		{"no key", announced, nil, many, -1},
	} {
		p, _ := endorsePeer(t)
		pa := ltepwire.PeerAnnounce{Services: 1, Pk: tc.pk}
		p.attachEndorsements(&pa, func() (ed25519.PrivateKey, [][32]byte) { return tc.priv, tc.keys })
		if len(pa.Endorsed) != max(tc.want, 0) || ltepwire.VerifyEndorsements(pa) != (tc.want >= 0) {
			t.Errorf("%s: %d keys, verifies=%v", tc.name, len(pa.Endorsed), ltepwire.VerifyEndorsements(pa))
		}
	}
}
