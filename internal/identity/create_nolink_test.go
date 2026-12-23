package identity

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestCreateWithoutHardLinks: on a filesystem that cannot hard-link, first-run
// key creation must still succeed (O_EXCL fallback) with mode 0600.
// Not parallel: it swaps the package-level linkFile.
func TestCreateWithoutHardLinks(t *testing.T) {
	old := linkFile
	linkFile = func(string, string) error {
		return &os.LinkError{Op: "link", Err: errors.New("operation not supported")}
	}
	defer func() { linkFile = old }()

	path := filepath.Join(t.TempDir(), "id", "identity.key")
	id, err := Load(path, true)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != KeyFilePerms {
		t.Fatalf("mode %v", st.Mode().Perm())
	}
	linkFile = old
	again, err := Load(path, false)
	if err != nil || !again.PublicKey.Equal(id.PublicKey) {
		t.Fatalf("reload mismatch: %v", err)
	}
}
