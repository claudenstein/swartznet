package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

// adoptionFixture builds a single-file metainfo for `content` written under
// srcDir as `name`, returning the metainfo and the raw .torrent bytes.
func adoptionFixture(t *testing.T, srcDir, name string, content []byte) (*metainfo.MetaInfo, []byte) {
	t.Helper()
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(srcDir, name)
	if err := os.WriteFile(p, content, 0o644); err != nil {
		t.Fatal(err)
	}
	info := metainfo.Info{PieceLength: 16 * 1024}
	if err := info.BuildFromFilePath(p); err != nil {
		t.Fatal(err)
	}
	ib, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	mi := &metainfo.MetaInfo{InfoBytes: ib}
	raw, err := bencode.Marshal(*mi)
	if err != nil {
		t.Fatal(err)
	}
	return mi, raw
}

func waitAdopted(t *testing.T, e *Engine, ihHex string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		h, err := e.handleByHex(ihHex)
		if err == nil && h.T.BytesCompleted() == h.T.Length() && h.T.Length() > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("torrent %s never reached 100%%", ihHex)
}

// TestAddTorrentBytesAdoptsExistingContent pins the conservative-adoption fix:
// a .torrent added when the user ALREADY holds its content at
// <DataDir>/<name> must seed in place (100% with no peers) instead of sitting
// at 0% forever in the default layout.
func TestAddTorrentBytesAdoptsExistingContent(t *testing.T) {
	e := testEngine(t)
	content := []byte(strings.Repeat("adopt-me-", 500)) // 4500 B, one piece

	// Build the torrent from a throwaway source dir.
	src := t.TempDir()
	_, raw := adoptionFixture(t, src, "library.bin", content)
	_, ihHex, err := parseTorrentBytes(raw)
	if err != nil {
		t.Fatal(err)
	}

	// The user's existing content, at exactly the location the probe checks.
	dest := filepath.Join(e.cfg.DataDir, "library.bin")
	if err := os.MkdirAll(e.cfg.DataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, content, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := e.AddTorrentBytes(raw); err != nil {
		t.Fatal(err)
	}
	waitAdopted(t, e, ihHex, 10*time.Second)

	// The session must record the seed-in-place location so a restart keeps
	// seeding from it (data_path + content_name).
	entries := e.sess.list()
	var found *sessionEntry
	for i := range entries {
		if entries[i].InfoHash == ihHex {
			found = &entries[i]
			break
		}
	}
	if found == nil {
		t.Fatal("session entry missing after adopted add")
	}
	if found.DataPath != e.cfg.DataDir || found.ContentName != "library.bin" {
		t.Fatalf("session row not seed-in-place: data_path=%q content_name=%q (want %q / %q)",
			found.DataPath, found.ContentName, e.cfg.DataDir, "library.bin")
	}
}

// TestAddTorrentBytesNoAdoptionOnMismatch pins the fail-closed half: content
// that is merely the right NAME and SIZE but different BYTES must NOT be
// adopted — the first-piece hash check rejects it, so the add takes the normal
// (non-seed-in-place) path and the session row stays WITHOUT data_path.
//
// The assertion is on the probe decision and the session shape, not the final
// byte count: anacrolix's part-file completion can infer a same-size existing
// file complete even on the non-adopted path, which would make a byte-count
// check pass for the wrong reason.
func TestAddTorrentBytesNoAdoptionOnMismatch(t *testing.T) {
	e := testEngine(t)
	content := []byte(strings.Repeat("real-content-", 500))

	src := t.TempDir()
	_, raw := adoptionFixture(t, src, "mismatch.bin", content)
	mi, ihHex, err := parseTorrentBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		t.Fatal(err)
	}

	// Same name, same size, DIFFERENT bytes.
	if err := os.MkdirAll(e.cfg.DataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	decoy := make([]byte, len(content))
	for i := range decoy {
		decoy[i] = 'X'
	}
	if err := os.WriteFile(filepath.Join(e.cfg.DataDir, "mismatch.bin"), decoy, 0o644); err != nil {
		t.Fatal(err)
	}

	// The probe itself must reject the decoy (this is the load-bearing check).
	if got := e.probeAdoption(&info, ihHex); got != "" {
		t.Fatalf("probe adopted same-name+size decoy at %q", got)
	}

	if _, err := e.AddTorrentBytes(raw); err != nil {
		t.Fatal(err)
	}
	// The add must NOT have taken the seed-in-place path: no data_path on the
	// session row.
	for _, ent := range e.sess.list() {
		if ent.InfoHash == ihHex && ent.DataPath != "" {
			t.Fatalf("decoy was adopted: session data_path=%q", ent.DataPath)
		}
	}
}

// TestAddTorrentBytesNoAdoptionWhenAbsent pins that a fresh add with no
// existing content is unaffected (still 0%, normal download path).
func TestAddTorrentBytesNoAdoptionWhenAbsent(t *testing.T) {
	e := testEngine(t)
	content := []byte(strings.Repeat("fresh-", 500))
	src := t.TempDir()
	_, raw := adoptionFixture(t, src, "fresh.bin", content)
	_, ihHex, err := parseTorrentBytes(raw)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := e.AddTorrentBytes(raw); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	h, err := e.handleByHex(ihHex)
	if err != nil {
		t.Fatal(err)
	}
	if h.T.BytesCompleted() != 0 {
		t.Fatalf("fresh add should start at 0%%, got %d/%d", h.T.BytesCompleted(), h.T.Length())
	}
}

// TestAdoptableLayoutRejectsV2 pins the v2-hybrid exclusion: an info dict with
// a file tree is never adopted (its piece layout isn't reconstructible from v1
// files alone).
func TestAdoptableLayoutRejectsV2(t *testing.T) {
	if adoptableLayout(&metainfo.Info{MetaVersion: 2, Name: "x", Length: 10, Pieces: make([]byte, 20)}) {
		t.Fatal("v2-hybrid info reported adoptable")
	}
	if !adoptableLayout(&metainfo.Info{Name: "x", Length: 10, Pieces: make([]byte, 20)}) {
		t.Fatal("v1 single-file info reported non-adoptable")
	}
}

// TestAdoptionCandidateRejectsUnsafeNames pins the path-escape guard: names
// that could escape DataDir (empty, ".", "..", or carrying a separator on the
// host OS) are rejected. A backslash is only a separator on Windows, so it is
// rejected there and allowed as a literal filename component elsewhere.
func TestAdoptionCandidateRejectsUnsafeNames(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "a/b"} {
		if got := adoptionCandidate("/data", bad); got != "" {
			t.Errorf("adoptionCandidate(%q) = %q, want empty", bad, got)
		}
	}
	if strings.ContainsRune("a\\b", os.PathSeparator) {
		// Windows: a backslash is a separator and must be rejected.
		if got := adoptionCandidate(`C:\data`, `a\b`); got != "" {
			t.Errorf("adoptionCandidate backslash on Windows = %q, want empty", got)
		}
	}
	if got := adoptionCandidate("/data", "book"); got != filepath.Join("/data", "book") {
		t.Errorf("adoptionCandidate good name = %q", got)
	}
}

// TestAdoptionLayoutCompleteMultiFile pins the multi-file exactness check: a
// directory matching the declared file list (and no extras) is complete; a
// missing or extra file is not.
func TestAdoptionLayoutCompleteMultiFile(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{"a.txt": "hello", "sub/b.txt": "world!!"}
	mi := BuildMultiFileTorrentForAdoption(t, dir, files)
	info, err := mi.UnmarshalInfo()
	if err != nil {
		t.Fatal(err)
	}
	info0, err := mi.UnmarshalInfo()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, info0.Name)
	// Write the declared tree under root.
	for rel, content := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if !adoptionLayoutComplete(root, &info) {
		t.Fatal("exact multi-file tree rejected")
	}
	// An extra file must fail the probe.
	if err := os.WriteFile(filepath.Join(root, "extra.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if adoptionLayoutComplete(root, &info) {
		t.Fatal("extra file accepted")
	}
}

// BuildMultiFileTorrentForAdoption mirrors wirecompat.BuildMultiFileTorrent for
// the engine package (which cannot import the test-only wirecompat helper).
func BuildMultiFileTorrentForAdoption(t *testing.T, dir string, files map[string]string) *metainfo.MetaInfo {
	t.Helper()
	info := metainfo.Info{PieceLength: 16 * 1024}
	// BuildFromFilePath walks the dir; write files first.
	for rel, content := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := info.BuildFromFilePath(dir); err != nil {
		t.Fatal(err)
	}
	ib, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	return &metainfo.MetaInfo{InfoBytes: ib}
}

var _ = context.Background // keep context imported for future harness use

// TestMarshalSessionCopyBackfillsInfoBytes pins the E6 fix: a caller-built
// metainfo with no InfoBytes would, naively bencoded, omit the "info" dict —
// the session copy would then fail metainfo.Load on every restore and the
// torrent would re-add broken forever. marshalSessionCopy backfills InfoBytes
// from the LIVE torrent's metainfo (which anacrolix populates once metadata is
// known), so the persisted copy is always reloadable.
func TestMarshalSessionCopyBackfillsInfoBytes(t *testing.T) {
	e := testEngine(t)
	content := []byte(strings.Repeat("e6-backfill-", 400))

	src := t.TempDir()
	mi, _ := adoptionFixture(t, src, "e6.bin", content)
	wantIH := mi.HashInfoBytes()

	// Add the REAL metainfo so an anacrolix torrent (and its live metainfo,
	// which anacrolix populates with InfoBytes once metadata is known) exists.
	h, err := e.AddTorrentMetaInfo(mi)
	if err != nil {
		t.Fatal(err)
	}
	<-h.T.GotInfo()

	// A caller-built copy with InfoBytes stripped — the exact shape that would
	// marshal to an info-less .torrent without the backfill.
	stripped := &metainfo.MetaInfo{
		CreationDate: mi.CreationDate,
		Comment:      mi.Comment,
		// InfoBytes deliberately empty.
	}
	raw, err := marshalSessionCopy(h.T, stripped)
	if err != nil {
		t.Fatal(err)
	}
	if len(stripped.InfoBytes) == 0 {
		t.Fatal("marshalSessionCopy did not backfill InfoBytes from the live torrent")
	}
	reloaded, err := metainfo.Load(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("backfilled session copy fails to reload: %v", err)
	}
	if reloaded.HashInfoBytes() != wantIH {
		t.Fatalf("reloaded infohash %s != %s", reloaded.HashInfoBytes(), wantIH)
	}

	// Contrast: WITHOUT the backfill, the same stripped metainfo marshals to an
	// info-less document ("d e" — an empty dict). metainfo.Load accepts it but
	// UnmarshalInfo then fails (EOF), which is exactly the "session copy fails
	// to reload on every restore" failure mode the fix prevents. This documents
	// WHY the backfill is load-bearing.
	naive := &metainfo.MetaInfo{CreationDate: mi.CreationDate} // InfoBytes empty
	naiveBytes, err := bencode.Marshal(*naive)
	if err != nil {
		t.Fatal(err)
	}
	naiveReloaded, err := metainfo.Load(bytes.NewReader(naiveBytes))
	if err != nil {
		t.Fatalf("info-less marshal should still Load: %v", err)
	}
	if _, err := naiveReloaded.UnmarshalInfo(); err == nil {
		t.Fatal("info-less marshal should fail UnmarshalInfo (the bug the fix prevents)")
	}
}

// Each strictness rule on its own: a layout that is wrong only past the first
// piece still matches the first-piece hash, so the size and count checks are
// all that keep it from being adopted as complete.
func TestAdoptionRejectsLayoutsWrongPastFirstPiece(t *testing.T) {
	dir := t.TempDir()
	first := strings.Repeat("a", 16*1024) // exactly piece 0
	mi := BuildMultiFileTorrentForAdoption(t, dir, map[string]string{"a.bin": first, "b.bin": "tail", "empty": ""})
	info, err := mi.UnmarshalInfo()
	if err != nil {
		t.Fatal(err)
	}
	if !adoptionLayoutComplete(dir, &info) {
		t.Fatal("control: exact layout rejected")
	}
	put := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("empty", "not empty")
	if adoptionLayoutComplete(dir, &info) {
		t.Error("adopted with content in a file the torrent declares empty")
	}
	put("empty", "")
	put("b.bin", "ta")
	if adoptionLayoutComplete(dir, &info) {
		t.Error("adopted with a truncated later file")
	}
	if err := os.Remove(filepath.Join(dir, "b.bin")); err != nil {
		t.Fatal(err)
	}
	if adoptionLayoutComplete(dir, &info) {
		t.Error("adopted with a later file missing")
	}

	single := filepath.Join(t.TempDir(), "one.bin")
	if err := os.WriteFile(single, []byte(first+"tail"), 0o644); err != nil {
		t.Fatal(err)
	}
	one := metainfo.Info{PieceLength: 16 * 1024}
	if err := one.BuildFromFilePath(single); err != nil {
		t.Fatal(err)
	}
	if !adoptionLayoutComplete(single, &one) {
		t.Fatal("control: exact single file rejected")
	}
	if err := os.WriteFile(single, []byte(first), 0o644); err != nil {
		t.Fatal(err)
	}
	if adoptionLayoutComplete(single, &one) {
		t.Error("adopted a truncated single file")
	}
}
