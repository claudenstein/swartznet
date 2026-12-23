package identity

import (
	"path/filepath"
	"sync"
	"testing"
)

// TestConcurrentFirstCreateAgrees: racing first starts must all end up with
// the one key that is on disk (no overwrite of an already-published key).
func TestConcurrentFirstCreateAgrees(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "id", "identity.key")
	const n = 16
	ids := make([]*Identity, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			id, err := Load(path, true)
			if err != nil {
				t.Errorf("Load %d: %v", i, err)
				return
			}
			ids[i] = id
		}(i)
	}
	close(start)
	wg.Wait()
	disk, err := Load(path, false)
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range ids {
		if id != nil && id.PublicKeyHex() != disk.PublicKeyHex() {
			t.Fatalf("goroutine %d holds a key that is not the one on disk", i)
		}
	}
}
