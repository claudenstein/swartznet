package indexer_test

import (
	"testing"

	"github.com/swartznet/swartznet/internal/indexer"
)

// The pagination tests shrink the page size; this pins the production value.
func TestDefaultScanBatchIs1000(t *testing.T) {
	if indexer.DefaultScanBatch != 1000 {
		t.Fatalf("DefaultScanBatch = %d, want 1000", indexer.DefaultScanBatch)
	}
}
