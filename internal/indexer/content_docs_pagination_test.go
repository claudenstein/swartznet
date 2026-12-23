package indexer_test

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/swartznet/swartznet/internal/indexer"
)

// TestContentDocsForInfoHashPaginatesPastBatchSize covers the
// `from += batch` increment in ContentDocsForInfoHash at
// indexer.go:485. Index 1001 content docs under one infohash;
// the second iteration starts at from=1000 and the merged slice
// must include all 1001 entries.
func TestContentDocsForInfoHashPaginatesPastBatchSize(t *testing.T) {
	t.Parallel()
	for _, total := range []int{41, 40, 20} {
		t.Run(fmt.Sprint(total), func(t *testing.T) { t.Parallel(); checkContentPagination(t, total) })
	}
}

func checkContentPagination(t *testing.T, total int) {
	idx, err := indexer.Open(filepath.Join(t.TempDir(), "idx"))
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	indexer.SetScanBatchForTest(idx, 20)

	const ih = "abababababababababababababababababababab"
	if err := idx.IndexTorrent(indexer.TorrentDoc{
		InfoHash: ih,
		Name:     "paginated",
	}); err != nil {
		t.Fatalf("IndexTorrent: %v", err)
	}

	for i := 0; i < total; i++ {
		if err := idx.IndexContent(indexer.ContentDoc{
			InfoHash:   ih,
			FileIndex:  i,
			ChunkIndex: 0,
			Text:       fmt.Sprintf("chunk-%d", i),
		}); err != nil {
			t.Fatalf("IndexContent %d: %v", i, err)
		}
	}

	docs, err := idx.ContentDocsForInfoHash(ih)
	if err != nil {
		t.Fatalf("ContentDocsForInfoHash: %v", err)
	}
	if len(docs) != total {
		t.Errorf("got %d docs, want %d", len(docs), total)
	}
}
