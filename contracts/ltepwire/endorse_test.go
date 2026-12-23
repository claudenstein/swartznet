package ltepwire_test

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"testing"

	"github.com/swartznet/swartznet/contracts/ltepwire"
)

func signedAnnounce(t *testing.T) (ltepwire.PeerAnnounce, ed25519.PrivateKey) {
	t.Helper()
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
	pa := ltepwire.PeerAnnounce{Services: 1, Endorsed: [][]byte{bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)}}
	if err := ltepwire.SignEndorsements(&pa, priv, 1700000000); err != nil {
		t.Fatal(err)
	}
	return pa, priv
}

func TestEndorsementRoundTripAndTamper(t *testing.T) {
	pa, priv := signedAnnounce(t)
	raw, err := ltepwire.EncodePeerAnnounce(pa)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := ltepwire.DecodePeerAnnounce(raw)
	if err != nil || !ltepwire.VerifyEndorsements(dec) {
		t.Fatalf("signed list did not verify (err %v)", err)
	}
	for name, change := range map[string]func(*ltepwire.PeerAnnounce){
		"other time":     func(p *ltepwire.PeerAnnounce) { p.EndorsedAt++ },
		"other key":      func(p *ltepwire.PeerAnnounce) { p.Pk = bytes.Repeat([]byte{9}, 32) },
		"entry added":    func(p *ltepwire.PeerAnnounce) { p.Endorsed = append(p.Endorsed, bytes.Repeat([]byte{3}, 32)) },
		"entry removed":  func(p *ltepwire.PeerAnnounce) { p.Endorsed = p.Endorsed[:1] },
		"entry replaced": func(p *ltepwire.PeerAnnounce) { p.Endorsed[0] = bytes.Repeat([]byte{4}, 32) },
		"no signature":   func(p *ltepwire.PeerAnnounce) { p.EndorsedSig = nil },
		"short key":      func(p *ltepwire.PeerAnnounce) { p.Pk = p.Pk[:5] },
		"empty list":     func(p *ltepwire.PeerAnnounce) { p.Endorsed = nil },
	} {
		c, err := ltepwire.DecodePeerAnnounce(raw)
		if err != nil {
			t.Fatal(err)
		}
		change(&c)
		if ltepwire.VerifyEndorsements(c) {
			t.Errorf("%s: still verifies", name)
		}
	}
	if err := ltepwire.SignEndorsements(&pa, priv[:10], 1); err == nil {
		t.Error("a short private key was accepted")
	}
}

// The signature layout is frozen: ed25519 is deterministic, so the bytes are too.
func TestEndorsementGolden(t *testing.T) {
	pa, _ := signedAnnounce(t)
	if got := hex.EncodeToString(pa.EndorsedSig); got != goldenEndorseSig {
		t.Fatalf("signature changed:\n got %s\nwant %s", got, goldenEndorseSig)
	}
}

// An announce without endorsements must encode exactly as before the fields existed.
func TestAnnounceWithoutEndorsementsUnchanged(t *testing.T) {
	raw, err := ltepwire.EncodePeerAnnounce(ltepwire.PeerAnnounce{Services: 1})
	if err != nil || string(raw) != "d8:msg_typei3e8:servicesi1e1:vi1ee" {
		t.Fatalf("got %q err %v", raw, err)
	}
}

// Computed independently (Python cryptography) from the documented layout.
const goldenEndorseSig = "42f7a4e444406c808edefa98edcde424a7a7d6ecac693fb790668b96657c6004a8eed5d8432f145a2d72cae7553ff81d69bb62300ef1740fda2026bb0dfab606"
