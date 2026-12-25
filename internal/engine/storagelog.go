package engine

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"strings"

	"github.com/anacrolix/torrent/storage"
)

// storageLogger passes the library's storage messages to log, minus one false
// alarm. When a file turns out complete, the library flushes "<name>.part" even if
// the file already has its final name (a seed being verified, or two last pieces
// finishing together), and warns that the ".part" does not exist.
func storageLogger(log *slog.Logger) *slog.Logger {
	return slog.New(storageLogHandler{log.Handler()})
}

type storageLogHandler struct{ slog.Handler }

func (h storageLogHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "error flushing file before promotion" && alreadyPromoted(r) {
		return nil
	}
	return h.Handler.Handle(ctx, r)
}

func (h storageLogHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return storageLogHandler{h.Handler.WithAttrs(as)}
}

func (h storageLogHandler) WithGroup(name string) slog.Handler {
	return storageLogHandler{h.Handler.WithGroup(name)}
}

// alreadyPromoted reports whether the ".part" is missing because the file is
// already in place. Any other failed flush stays visible.
func alreadyPromoted(r slog.Record) bool {
	var part string
	var err error
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "file":
			part = a.Value.String()
		case "err":
			err, _ = a.Value.Any().(error)
		}
		return true
	})
	final, ok := strings.CutSuffix(part, ".part")
	if !ok || !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	_, statErr := os.Lstat(final)
	return statErr == nil
}

// defaultStorage is the storage the library would build for dir by itself, with our
// logger. The library does not close a storage it was given: the caller must.
func defaultStorage(dir string, log *slog.Logger) storage.ClientImplCloser {
	_ = os.MkdirAll(dir, 0o700) // a failure shows up when the database is opened
	done, err := storage.NewDefaultPieceCompletionForDir(dir)
	if err != nil {
		log.Warn("engine.piece_completion_open_err", "dir", dir, "err", err)
		done = storage.NewMapPieceCompletion()
	}
	return storage.NewFileOpts(storage.NewFileClientOpts{
		ClientBaseDir:   dir,
		PieceCompletion: done,
		Logger:          storageLogger(log),
	})
}
