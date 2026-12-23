package daemon

import (
	"crypto/ed25519"
	"encoding/hex"
	"log/slog"

	"github.com/swartznet/swartznet/internal/admission"
	"github.com/swartznet/swartznet/internal/dhtindex"
	"github.com/swartznet/swartznet/internal/engine"
	"github.com/swartznet/swartznet/internal/reputation"
)

// admissionBridge feeds the admission engine from the swarm and adds every
// publisher it admits to the DHT lookup set as an explicit entry, so gossip
// cannot push it out. lookup is nil when the DHT is off.
type admissionBridge struct {
	adm    *admission.AdmissionEngine
	lookup *dhtindex.Lookup
	log    *slog.Logger
}

func (b *admissionBridge) admitted(pub [32]byte, label string) {
	if b.lookup != nil {
		b.lookup.AddIndexer(pub, label)
	}
	b.log.Debug("daemon.publisher_admitted", "pubkey", hex.EncodeToString(pub[:]), "label", label)
}

// NoteEndorsements satisfies swarmsearch.EndorsementSink.
func (b *admissionBridge) NoteEndorsements(endorser [32]byte, at int64, cands [][32]byte) {
	for _, pub := range b.adm.IngestEndorsements(endorser, at, cands) {
		b.admitted(pub, "endorsed")
	}
}

// NotePublisherSeen satisfies swarmsearch.PublisherObserver: the key signed a
// record we verified.
func (b *admissionBridge) NotePublisherSeen(pub [32]byte) {
	if b.lookup != nil {
		b.lookup.NotePublisherSeen(pub)
	}
	if !b.adm.IsAdmitted(pub) && b.adm.CandidateFromCrawl(pub, true) {
		b.admitted(pub, "known")
	}
}

// startAdmission builds the admission engine, admits the operator's seeds.json
// keys as anchors and wires the live channels. No trust root ships with the code:
// without a seed list or a trust list nobody is admitted.
func (d *Daemon) startAdmission(eng *engine.Engine) {
	seeds, _ := reputation.ReadSeedList(d.Cfg.SeedListPath) // errors already logged by the engine
	anchors := append([]string(nil), admission.DefaultAnchorPubkeys...)
	for _, s := range seeds {
		anchors = append(anchors, hex.EncodeToString(s.PubKey[:]))
	}
	adm, err := admission.NewEngine(admission.DefaultPolicy(), reputationView{eng: eng}, anchors, d.Log)
	if err != nil {
		d.Log.Warn("daemon.admission_init_err", "err", err)
		return
	}
	d.admission = adm
	b := &admissionBridge{adm: adm, lookup: eng.DHTLookup(), log: d.Log}
	for _, s := range seeds {
		if adm.AdmitAnchor(s.PubKey, s.Label) {
			label := s.Label
			if label == "" {
				label = "seed"
			}
			b.admitted(s.PubKey, label)
		}
	}
	eng.SwarmSearch().SetEndorsementSink(b)
	eng.SwarmSearch().SetPublisherObserver(b)
	if d.Cfg.EndorseTrusted && d.Identity != nil {
		priv := d.Identity.PrivateKey
		eng.SwarmSearch().SetEndorsementSource(func() (ed25519.PrivateKey, [][32]byte) {
			return priv, trustedKeys(eng)
		})
	}
}

// trustedKeys is the trust list as raw keys, in its stable listing order.
func trustedKeys(eng *engine.Engine) [][32]byte {
	store := eng.TrustStore()
	if store == nil {
		return nil
	}
	var out [][32]byte
	for _, e := range store.List() {
		if raw, err := hex.DecodeString(e.PubKeyHex); err == nil && len(raw) == 32 {
			out = append(out, [32]byte(raw))
		}
	}
	return out
}
