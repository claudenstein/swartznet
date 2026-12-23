package indexer

// SetScanBatchForTest shrinks the page size of the full-index walks so
// pagination boundaries are reachable with a handful of documents.
func SetScanBatchForTest(i *Index, n int) { i.scanBatch = n }

// DefaultScanBatch exposes the production page size so a test can pin it.
const DefaultScanBatch = defaultScanBatch

// SetAfterStatsPageForTest registers a callback run between Stats' corpus
// scan pages, with the index mutex released.
func SetAfterStatsPageForTest(i *Index, f func()) { i.afterStatsPage = f }
