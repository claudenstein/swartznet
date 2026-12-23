package trust

import (
	"fmt"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

// TestConcurrentMutationsPersistNewestState: after concurrent Adds the file
// must equal the in-memory list (a stale snapshot must not win the rename).
func TestConcurrentMutationsPersistNewestState(t *testing.T) {
	t.Parallel()
	for round := 0; round < 40; round++ {
		path := filepath.Join(t.TempDir(), "trust.json")
		s, err := LoadOrCreate(path)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				_ = s.Add(fmt.Sprintf("%064x", i+1), "")
			}(i)
		}
		wg.Wait()
		re, err := LoadOrCreate(path)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(re.List(), s.List()) {
			t.Fatalf("round %d: disk has %d entries, memory %d", round, len(re.List()), len(s.List()))
		}
	}
}
