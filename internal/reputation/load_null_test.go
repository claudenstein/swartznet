package reputation

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLoadTrackerSanitisesNullAndUppercase: a null record must not panic and
// uppercase keys must resolve under their lowercase form.
func TestLoadTrackerSanitisesNullAndUppercase(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "rep.json")
	if err := os.WriteFile(path, []byte(`{"records":{"aa":null,"BB":{"hits_returned":3}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tr, err := LoadOrCreateTracker(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = tr.Score("aa")
	tr.RecordReturned("aa", 1)
	if _, ok := tr.Records["bb"]; !ok {
		t.Fatal("uppercase key not normalised")
	}
	_ = tr.Score("bb")
}
