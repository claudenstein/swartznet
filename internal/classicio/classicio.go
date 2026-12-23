// Package classicio makes anacrolix/torrent read and write files with ordinary
// calls instead of memory maps. The library's mmap mode keeps every file it has
// touched open until the process exits: on Windows a removed torrent's files
// cannot be deleted, elsewhere deleting them frees no disk space, and truncating
// a mapped file crashes the process.
//
// The library picks the mode from an environment variable while its storage
// package initialises, so this package must initialise first. It does: Go
// initialises packages in import-path order as soon as their imports are ready,
// this one needs only os, and storage needs net/http, which sorts after both.
// TestFilesClosedWithEngine (internal/engine) fails if that stops being true.
// Import nothing else here.
package classicio

import "os"

const env = "TORRENT_STORAGE_DEFAULT_FILE_IO"

func init() {
	if _, set := os.LookupEnv(env); !set {
		_ = os.Setenv(env, "classic")
	}
}
