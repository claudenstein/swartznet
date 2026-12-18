package engine

import (
	"crypto/sha1"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/anacrolix/torrent/metainfo"
)

// This file implements CONSERVATIVE content adoption for the plain
// .torrent-add paths (AddTorrentBytes / AddTorrentFile, and the HTTP /add +
// GUI equivalents that funnel through them). Those paths used to hand the
// metainfo to anacrolix with its DEFAULT storage layout, which resolves every
// file at <DataDir>/<torrent-name>/… and never rehashes pre-existing data. A
// user who already holds the content under DataDir at the torrent's own name
// (the shape a seed-in-place session, a moved library, or a large pre-seeded
// dump produces) would re-add the .torrent, watch it sit at 0% forever, and —
// because the session row carried no data_path/content_name — never seed it
// after a restart either.
//
// Adoption is strictly conservative and never moves, renames, or rewrites
// content. It runs as a PROBE BEFORE the torrent is first added, because
// anacrolix caches a torrent by infohash: re-adding the same infohash with a
// different storage layout later returns the already-cached object and never
// re-resolves the files, so the layout must be chosen up front.
//
//  1. probeAdoption inspects <DataDir>/<torrent-name> (single-file: the
//     regular file; multi-file: the directory) for EXACTLY the torrent's file
//     list — every declared file present as a regular file at its exact
//     expected length, no extra regular files underneath, and the FIRST piece
//     of the content re-hashed and compared against the torrent's piece hash.
//     The hash check is what distinguishes "this is the content" from "a
//     same-name, same-size file that happens to live here".
//  2. On a match the add proceeds through the seed-in-place path
//     (addSeedSpec) rooted at that location, so the files resolve in place and
//     the background verify marks the torrent 100% with no peers. The session
//     row records data_path/content_name so the seed-in-place location survives
//     restarts.
//  3. Anything else — no candidate, partial/stale layout, hash mismatch,
//     v2-hybrid torrent, probe timeout — falls through to the normal
//     default-layout add. Adoption can only ever turn "0% forever" into
//     "seeding"; it never changes the behavior of a fresh download.
const (
	// adoptionProbeTimeout bounds the existence probe + first-piece hash so a
	// pathological DataDir (slow network mount) can never stall an add. The
	// work is one stat walk plus a single piece-length read.
	adoptionProbeTimeout = 5 * time.Second
)

// adoptableLayout reports whether a torrent's content can be adopted from
// <DataDir>/<name> under the conservative rules: a v1 torrent (single- or
// multi-file) with a usable name, declared pieces, and — for single-file — a
// positive length. v2-hybrid torrents are excluded on purpose: their piece
// layout is not fully reconstructible from the v1 files alone.
func adoptableLayout(info *metainfo.Info) bool {
	if info == nil || info.HasV2() {
		return false
	}
	name := info.BestName()
	if name == "" || name == metainfo.NoName {
		return false
	}
	if len(info.Pieces) < sha1.Size {
		return false // no piece hashes to verify against
	}
	if len(info.Files) == 0 {
		return info.Length > 0
	}
	return true
}

// adoptionCandidate returns the on-disk path the conservative probe inspects:
// <dataDir>/<name>. Empty when the name is unsafe to join (empty, ".", "..", or
// carrying a separator — a malformed info dict must never escape DataDir).
func adoptionCandidate(dataDir, name string) string {
	if name == "" || name == "." || name == ".." ||
		strings.ContainsRune(name, '/') || strings.ContainsRune(name, os.PathSeparator) {
		return ""
	}
	return filepath.Join(dataDir, name)
}

// errAdoptionUnexpected is the WalkDir sentinel for "the layout does not match
// the torrent" — it aborts the walk and fails the probe.
var errAdoptionUnexpected = errAdoptionMismatchType{}

type errAdoptionMismatchType struct{}

func (errAdoptionMismatchType) Error() string { return "adoption: layout mismatch" }

// adoptionLayoutComplete reports whether `path` holds exactly the torrent's
// file list AND the first piece of its content hashes to the torrent's first
// piece hash:
//
//   - every declared file present as a regular file at its exact expected
//     length (zero-length files must exist but their size is not checked),
//   - no extra regular files underneath (multi-file),
//   - the concatenation of the first piece's worth of bytes, taken across the
//     declared files in order, SHA1-matches info.Pieces[0:20].
//
// The exactness keeps a partial or stale directory from being adopted; the hash
// keeps a same-name, same-size-but-different-content file from being adopted.
func adoptionLayoutComplete(path string, info *metainfo.Info) bool {
	st, err := os.Stat(path)
	if err != nil {
		return false
	}
	files := info.UpvertedFiles()
	if len(files) == 0 {
		return false
	}
	if len(files) == 1 && files[0].Path == nil {
		// Single-file torrent: path must be the regular file itself.
		if st.IsDir() || st.Size() != files[0].Length {
			return false
		}
		f, err := os.Open(path)
		if err != nil {
			return false
		}
		defer f.Close()
		return adoptionStreamPrefixMatches(f, info, files[0].Length)
	}
	// Multi-file torrent: path must be a directory holding every file.
	if !st.IsDir() {
		return false
	}
	declared := make(map[string]int64, len(files))
	for i := range files {
		declared[strings.Join(files[i].BestPath(), "/")] = files[i].Length
	}
	seen := 0
	walkErr := filepath.WalkDir(path, func(cur string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(path, cur)
		if relErr != nil {
			return relErr
		}
		key := filepath.ToSlash(rel)
		want, ok := declared[key]
		if !ok {
			return errAdoptionUnexpected
		}
		fi, statErr := d.Info()
		if statErr != nil {
			return statErr
		}
		if want > 0 && fi.Size() != want {
			return errAdoptionUnexpected
		}
		seen++
		return nil
	})
	if walkErr != nil {
		return false
	}
	if seen != len(declared) {
		return false
	}
	// Hash the first piece as a CONCATENATED stream across the declared files
	// in order (a piece can span file boundaries), rooted at the candidate dir.
	n := firstPieceBoundary(info, files)
	if n <= 0 {
		return true // empty torrent: layout exactness is the whole check
	}
	h := sha1.New()
	remaining := n
	for i := range files {
		if remaining <= 0 {
			break
		}
		p := filepath.Join(append([]string{path}, files[i].BestPath()...)...)
		f, err := os.Open(p)
		if err != nil {
			return false
		}
		want := files[i].Length
		if want > remaining {
			want = remaining
		}
		written, err := io.CopyN(h, io.LimitReader(f, want), want)
		_ = f.Close()
		if err != nil || written != want {
			return false
		}
		remaining -= want
	}
	if remaining > 0 {
		return false
	}
	got := h.Sum(nil)
	return string(got) == string(info.Pieces[:sha1.Size])
}

// firstPieceBoundary returns the byte offset (within the concatenated file
// stream) where piece 0 ends: min(pieceLength, total length). The first piece
// is what the probe hashes; it never spans more than pieceLength bytes.
func firstPieceBoundary(info *metainfo.Info, files []metainfo.FileInfo) int64 {
	var total int64
	for i := range files {
		total += files[i].Length
	}
	if info.PieceLength <= 0 || total < info.PieceLength {
		return total
	}
	return info.PieceLength
}

// adoptionStreamPrefixMatches reads the first `n` bytes from a single-file
// torrent's content stream and compares their SHA1 against the torrent's first
// piece hash. A short read or any mismatch fails closed.
func adoptionStreamPrefixMatches(f *os.File, info *metainfo.Info, n int64) bool {
	if n <= 0 {
		return true // zero-length single file: nothing to hash
	}
	h := sha1.New()
	written, err := io.CopyN(h, f, n)
	if err != nil || written != n {
		return false
	}
	got := h.Sum(nil)
	return string(got) == string(info.Pieces[:sha1.Size])
}

// probeAdoption checks, WITHOUT any side effect, whether the torrent's content
// is already complete at <DataDir>/<name>. On a match it returns the content
// root (the candidate path) to hand to addSeedSpec; otherwise "".
func (e *Engine) probeAdoption(info *metainfo.Info, ihHex string) string {
	if e.cfg.DataDir == "" || !adoptableLayout(info) {
		return ""
	}
	cand := adoptionCandidate(e.cfg.DataDir, info.BestName())
	if cand == "" {
		return ""
	}
	done := make(chan bool, 1)
	go func() { done <- adoptionLayoutComplete(cand, info) }()
	select {
	case ok := <-done:
		if ok {
			e.log.Info("engine.adoption.candidate", "info_hash", ihHex, "path", cand)
			return cand
		}
		return ""
	case <-time.After(adoptionProbeTimeout):
		e.log.Debug("engine.adoption.probe_timeout", "info_hash", ihHex)
		return ""
	}
}
