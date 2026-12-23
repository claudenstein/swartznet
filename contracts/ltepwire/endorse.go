package ltepwire

import (
	"crypto/ed25519"
	"encoding/binary"
	"errors"
)

// EndorseDomain is the signing domain of an endorsement statement. A change of
// payload needs a new domain plus new field names, never in-band negotiation.
const EndorseDomain = "SN-ENDORSE-V1|"

var errEndorseKey = errors.New("ltepwire: bad endorser private key length")

// endorsePayload is EndorseDomain ‖ pk(32) ‖ t(8, little-endian) ‖ the endorsed
// keys in wire order (32 bytes each).
func endorsePayload(pk []byte, t int64, endorsed [][]byte) []byte {
	out := make([]byte, 0, len(EndorseDomain)+len(pk)+8+32*len(endorsed))
	out = append(out, EndorseDomain...)
	out = append(out, pk...)
	out = binary.LittleEndian.AppendUint64(out, uint64(t))
	for _, e := range endorsed {
		out = append(out, e...)
	}
	return out
}

// SignEndorsements fills pa.Pk, EndorsedAt and EndorsedSig for the list already
// in pa.Endorsed. The statement is about keys, not about a connection: anyone may
// relay it, and it still only speaks for the key that signed it.
func SignEndorsements(pa *PeerAnnounce, priv ed25519.PrivateKey, t int64) error {
	if len(priv) != ed25519.PrivateKeySize {
		return errEndorseKey
	}
	pa.Pk = append([]byte(nil), priv.Public().(ed25519.PublicKey)...)
	pa.EndorsedAt = t
	pa.EndorsedSig = ed25519.Sign(priv, endorsePayload(pa.Pk, t, pa.Endorsed))
	return nil
}

// VerifyEndorsements reports whether pa carries an endorsement list signed by
// pa.Pk. An empty signed list is valid: it withdraws everything. A list the decoder had to truncate or clean no longer verifies.
func VerifyEndorsements(pa PeerAnnounce) bool {
	return len(pa.Pk) == ed25519.PublicKeySize && len(pa.EndorsedSig) == ed25519.SignatureSize &&
		ed25519.Verify(ed25519.PublicKey(pa.Pk), endorsePayload(pa.Pk, pa.EndorsedAt, pa.Endorsed), pa.EndorsedSig)
}
