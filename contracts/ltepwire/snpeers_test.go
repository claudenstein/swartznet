package ltepwire

import (
	"bytes"
	"testing"

	"github.com/anacrolix/torrent/bencode"
)

func v4(a, b, c, d byte, port uint16) CompactAddr {
	return CompactAddr{IP: []byte{a, b, c, d}, Port: port}
}

func TestSnPeersRoundTrip(t *testing.T) {
	in := []CompactAddr{
		v4(1, 2, 3, 4, 6881),
		v4(10, 0, 0, 5, 51413),
		{IP: bytes.Repeat([]byte{0x20}, 16), Port: 6969}, // a v6 endpoint
	}
	frame, err := EncodeSnPeers(in)
	if err != nil {
		t.Fatal(err)
	}
	// It IS an sn_peers frame.
	if mt, err := PeekMsgType(frame); err != nil || mt != MsgTypeSnPeers {
		t.Fatalf("PeekMsgType = %d,%v want %d", mt, err, MsgTypeSnPeers)
	}
	out, err := DecodeSnPeers(frame)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 {
		t.Fatalf("decoded %d addrs, want 3: %+v", len(out), out)
	}
	for i := range in {
		if !bytes.Equal(out[i].IP, in[i].IP) || out[i].Port != in[i].Port {
			t.Errorf("addr[%d] = %+v, want %+v", i, out[i], in[i])
		}
	}
}

func TestSnPeersEncodeRejectsBadInput(t *testing.T) {
	// IP that is neither 4 nor 16 bytes.
	if _, err := EncodeSnPeers([]CompactAddr{{IP: []byte{1, 2, 3}, Port: 1}}); err == nil {
		t.Error("bad-length IP should error")
	}
	// Over the cap.
	big := make([]CompactAddr, MaxPeersPerGossip+1)
	for i := range big {
		big[i] = v4(1, 1, 1, byte(i), 1)
	}
	if _, err := EncodeSnPeers(big); err == nil {
		t.Error("over-cap encode should error")
	}
}

func TestSnPeersDecodeTolerant(t *testing.T) {
	// Hand-build a frame with trailing partial bytes + a zero-port record + a
	// zero-IP record, and confirm decode drops exactly those.
	good := v4(8, 8, 8, 8, 53)
	var v4blob []byte
	v4blob = append(v4blob, good.IP...)
	v4blob = append(v4blob, byte(good.Port>>8), byte(good.Port))
	v4blob = append(v4blob, 9, 9, 9, 9, 0, 0)       // zero port → dropped
	v4blob = append(v4blob, 0, 0, 0, 0, 0x1a, 0x0b) // zero IP → dropped
	v4blob = append(v4blob, 1, 2, 3)                // trailing partial → ignored

	// Marshal a SnPeers with our raw (partly malformed) blob directly.
	raw, err := marshalSnPeersRaw(v4blob, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := DecodeSnPeers(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || !bytes.Equal(out[0].IP, good.IP) || out[0].Port != good.Port {
		t.Fatalf("tolerant decode = %+v, want just %+v", out, good)
	}
}

func TestSnPeersDecodeCapTruncates(t *testing.T) {
	// A blob declaring far more than the cap decodes to at most MaxPeersPerGossip.
	var blob []byte
	for i := 0; i < MaxPeersPerGossip*3; i++ {
		blob = append(blob, 1, 1, 1, byte(i%250)+1, 0x1a, 0x0b)
	}
	raw, err := marshalSnPeersRaw(blob, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := DecodeSnPeers(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > MaxPeersPerGossip {
		t.Errorf("decoded %d addrs, want <= %d", len(out), MaxPeersPerGossip)
	}
}

func TestSnPeersWrongType(t *testing.T) {
	pa, _ := EncodePeerAnnounce(PeerAnnounce{})
	if _, err := DecodeSnPeers(pa); err == nil {
		t.Error("decoding a peer_announce as sn_peers should error")
	}
}

func TestPeerGossipBit(t *testing.T) {
	if Announced(Sharing{}, RuntimeFacts{}) != 0 {
		t.Error("empty facts should announce no bits")
	}
	m := ServiceBits(Announced(Sharing{}, RuntimeFacts{PeerGossip: true}))
	if !m.Has(BitPeerGossip) {
		t.Errorf("PeerGossip fact did not set bit 10 (0x400): mask=%#x", uint64(m))
	}
	if BitPeerGossip != 1<<10 {
		t.Errorf("BitPeerGossip = %#x, want 0x400", uint64(BitPeerGossip))
	}
}

// marshalSnPeersRaw builds an sn_peers frame with arbitrary (possibly malformed)
// v4/v6 blobs, for exercising the decoder's tolerance.
func marshalSnPeersRaw(v4blob, v6blob []byte) ([]byte, error) {
	return bencode.Marshal(SnPeers{MsgType: MsgTypeSnPeers, V4: v4blob, V6: v6blob})
}

// TestSnPeersDecodeMixedV4V6CapStraddle pins coverage gap #7: with the 32-cap
// straddling a v4+v6 mix (20 v4 + 20 v6 = 40 declared), decode keeps exactly
// the first 32 — all 20 v4 then the first 12 v6 — and drops the v6 tail. The
// v4-first ordering is a consumer-visible fairness property: a peer that floods
// v4 cannot crowd out every v6 peer beyond the cap.
func TestSnPeersDecodeMixedV4V6CapStraddle(t *testing.T) {
	var v4blob, v6blob []byte
	for i := 0; i < 20; i++ {
		v4blob = append(v4blob, 10, 0, 0, byte(i+1), 0x1a, 0x0b) // 10.0.0.x:6881
	}
	// 20 distinct valid v6 endpoints 2001:db8::1 .. 2001:db8::20 (16-byte IP +
	// 2-byte port each). net.IP.To16 of these is a real 16-byte address, so
	// isPublicIP + decode keep them (an all-zero or invalid v6 would be dropped).
	for i := 1; i <= 20; i++ {
		ip := append([]byte{0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, 0)
		ip[15] = byte(i) // distinct low byte per address
		v6blob = append(v6blob, ip[:16]...)
		v6blob = append(v6blob, 0x1a, 0x0b)
	}
	raw, err := marshalSnPeersRaw(v4blob, v6blob)
	if err != nil {
		t.Fatal(err)
	}
	out, err := DecodeSnPeers(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != MaxPeersPerGossip {
		t.Fatalf("decoded %d addrs, want exactly %d (the cap)", len(out), MaxPeersPerGossip)
	}
	// First 20 must be the v4 peers, in order.
	for i := 0; i < 20; i++ {
		if !bytes.Equal(out[i].IP, []byte{10, 0, 0, byte(i + 1)}) {
			t.Fatalf("v4 slot %d = %v, want 10.0.0.%d", i, out[i].IP, i+1)
		}
	}
	// The remaining 12 must be v6 peers (the first 12 of the 20 declared); the
	// v6 tail (indices 12..19) is dropped by the cap.
	for i := 20; i < MaxPeersPerGossip; i++ {
		if len(out[i].IP) != 16 {
			t.Fatalf("slot %d is not a v6 endpoint: %v", i, out[i].IP)
		}
	}
}
