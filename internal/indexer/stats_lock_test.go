package indexer_test

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/swartznet/swartznet/internal/indexer"
)

// Stats used to hold the global mutex for its whole corpus scan, starving
// Search/IndexContent while a Status page polled it. The hook runs between
// scan pages: if Stats still held the mutex, the Search below would
// deadlock (the test would time out) instead of returning.
func TestStatsReleasesLockBetweenPages(t *testing.T) {
	t.Parallel()
	idx, err := indexer.Open(filepath.Join(t.TempDir(), "idx"))
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	indexer.SetScanBatchForTest(idx, 5)
	for i := 0; i < 12; i++ {
		if err := idx.IndexContent(indexer.ContentDoc{
			InfoHash: "cccccccccccccccccccccccccccccccccccccccc", FileIndex: i,
			Text: fmt.Sprintf("alpha %d", i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	pages := 0
	indexer.SetAfterStatsPageForTest(idx, func() {
		pages++
		if _, err := idx.Search(indexer.SearchRequest{Query: "alpha"}); err != nil {
			t.Errorf("Search between Stats pages: %v", err)
		}
	})
	st, err := idx.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if pages < 3 || st.ContentCount != 12 {
		t.Errorf("pages=%d content=%d, want >=3 pages and 12 docs", pages, st.ContentCount)
	}
}
