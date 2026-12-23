package indexer

import (
	"path/filepath"
	"testing"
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
