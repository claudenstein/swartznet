//go:build !windows

package identity

import (
	"os"
	"syscall"
	"testing"
)

// TestCreateUnderHostileUmask pins the post-create Chmod (decision S1-6): a
// umask that strips owner bits must not brick the next load. This lives in a
// !windows file because syscall.Umask does not exist on Windows — a runtime
// skip cannot keep the package's tests compiling there.
func TestCreateUnderHostileUmask(t *testing.T) {
	path := keyPath(t) // create the temp dir before the umask bites
	old := syscall.Umask(0o277)
	defer syscall.Umask(old)
	if _, err := Load(path, true); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != KeyFilePerms {
		t.Fatalf("mode under umask 0277 = %#o, want %#o", st.Mode().Perm(), KeyFilePerms)
	}
	if _, err := Load(path, false); err != nil {
		t.Fatalf("immediate reload after hostile-umask create failed: %v", err)
	}
}
