package engine

import (
	"reflect"
	"testing"
	"unsafe"

	"github.com/anacrolix/torrent/metainfo"
)

// Pause and Resume resolve any infohash, a rendezvous one included. Resuming a
// meeting point must not lift the gate that keeps it from ever downloading.
func TestResumeNeverUngatesRendezvous(t *testing.T) {
	e := testEngine(t)
	h, err := e.AddRendezvous(metainfo.NewHashFromHex("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), false)
	if err != nil {
		t.Fatal(err)
	}
	h.reconcile()
	if !dataDownloadDisallowed(h) {
		t.Fatal("rendezvous swarm may download data after reconcile")
	}
}

// dataDownloadDisallowed reads anacrolix's private gate flag: it has a setter
// but no getter, and a metadata-less swarm shows no other sign of it.
func dataDownloadDisallowed(h *Handle) bool {
	f := reflect.ValueOf(h.T).Elem().FieldByName("dataDownloadDisallowed")
	return reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Interface().(interface{ IsSet() bool }).IsSet()
}
