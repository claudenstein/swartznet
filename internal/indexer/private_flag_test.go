package indexer

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func openTmp(t *testing.T) *Index {
	t.Helper()
	idx, err := Open(filepath.Join(t.TempDir(), "idx"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	return idx
}

// Only an unmarked document can be made public; the choice keeps every other
// field, and a private one stays private.
func TestSetPrivacy(t *testing.T) {
	idx := openTmp(t)
	old := TorrentDoc{InfoHash: ihOld, Name: "ancientone", FilePaths: []string{"a/b.txt", "c.txt"}, SizeBytes: 77, FileCount: 2, AddedAt: time.Unix(1_700_000_000, 0).UTC()}
	m := old.toBleve()
	delete(m, fieldPrivate)
	if err := idx.bleve.Index(old.docID(), m); err != nil {
		t.Fatal(err)
	}
	for _, d := range []TorrentDoc{{InfoHash: ihPriv, Name: "secretone", Private: true}, {InfoHash: ihPub, Name: "openone"}} {
		if err := idx.IndexTorrent(d); err != nil {
			t.Fatal(err)
		}
	}
	list, err := idx.UnmarkedTorrents()
	if err != nil || len(list) != 1 || list[0].InfoHash != ihOld {
		t.Fatalf("unmarked = %+v, %v", list, err)
	}
	if err := idx.SetPrivacy(ihPriv, false); !errors.Is(err, ErrPrivateTorrent) || idx.IsShareable(ihPriv) {
		t.Fatalf("a private torrent was made public: %v", err)
	}
	if err := idx.SetPrivacy("4444444444444444444444444444444444444444", false); !errors.Is(err, ErrNotIndexed) {
		t.Fatalf("absent torrent: %v", err)
	}
	if err := idx.SetPrivacy(ihOld, false); err != nil || !idx.IsShareable(ihOld) {
		t.Fatalf("marking public: %v", err)
	}
	docs, err := idx.AllTorrentDocs()
	if err != nil || len(docs) != 2 {
		t.Fatalf("shared docs = %+v, %v", docs, err)
	}
	for _, d := range docs {
		if d.InfoHash == ihOld && !reflect.DeepEqual(d, old) {
			t.Errorf("fields changed: %+v, want %+v", d, old)
		}
	}
	if err := idx.SetPrivacy(ihOld, true); err != nil || idx.IsShareable(ihOld) {
		t.Fatalf("marking private: %v", err)
	}
	if list, _ := idx.UnmarkedTorrents(); len(list) != 0 {
		t.Fatalf("still unmarked: %+v", list)
	}
}

const (
	ihPriv = "1111111111111111111111111111111111111111"
	ihPub  = "2222222222222222222222222222222222222222"
	ihOld  = "3333333333333333333333333333333333333333"
)

// Private documents stay in local search but are withheld from everything that
// leaves the node; documents written before the flag existed fail closed.
func TestPrivateFlagWithholdsFromNetworkFacingReads(t *testing.T) {
	idx := openTmp(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(idx.IndexTorrent(TorrentDoc{InfoHash: ihPriv, Name: "secretone", Private: true}))
	must(idx.IndexTorrent(TorrentDoc{InfoHash: ihPub, Name: "openone"}))
	// A pre-flag document: written without the private field.
	m := (TorrentDoc{InfoHash: ihOld, Name: "ancientone"}).toBleve()
	delete(m, fieldPrivate)
	must(idx.bleve.Index((TorrentDoc{InfoHash: ihOld}).docID(), m))

	if r, err := idx.Search(SearchRequest{Query: "secretone"}); err != nil || r.Total != 1 {
		t.Fatalf("private doc must stay locally searchable: %v %+v", err, r)
	}
	if idx.IsShareable(ihPriv) || idx.IsShareable(ihOld) || idx.IsShareable("4444444444444444444444444444444444444444") {
		t.Error("private, unflagged and absent docs must not be shareable")
	}
	if !idx.IsShareable(ihPub) {
		t.Error("explicitly public doc must be shareable")
	}
	docs, err := idx.AllTorrentDocs()
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 || docs[0].InfoHash != ihPub {
		t.Fatalf("AllTorrentDocs must export only public docs, got %+v", docs)
	}
}

// A later writer that does not know the torrent is private (companion import)
// must not flip it public.
func TestPrivateFlagIsSticky(t *testing.T) {
	idx := openTmp(t)
	if err := idx.IndexTorrent(TorrentDoc{InfoHash: ihPriv, Name: "secretone", Private: true}); err != nil {
		t.Fatal(err)
	}
	if err := idx.IndexTorrent(TorrentDoc{InfoHash: ihPriv, Name: "secretone"}); err != nil {
		t.Fatal(err)
	}
	if idx.IsShareable(ihPriv) {
		t.Fatal("a re-index without the flag made a private torrent shareable")
	}
}

// The private marker is bookkeeping, not searchable text: a query term such as
// "1" ("Apollo 1") must not match every torrent through the
// _all field.
func TestPrivateFlagNotSearchableText(t *testing.T) {
	idx := openTmp(t)
	if err := idx.IndexTorrent(TorrentDoc{InfoHash: ihPriv, Name: "secretone", Private: true}); err != nil {
		t.Fatal(err)
	}
	if err := idx.IndexTorrent(TorrentDoc{InfoHash: ihPub, Name: "openone"}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"1", "private", "public", "true", "false"} {
		r, err := idx.Search(SearchRequest{Query: q})
		if err != nil {
			t.Fatalf("query %q: %v", q, err)
		}
		if r.Total != 0 {
			t.Errorf("query %q matched %d torrent(s) through the private marker", q, r.Total)
		}
	}
}
