package companion

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// maxDecompressed bounds the decompressed companion payload — defence in depth
// against a gzip bomb from an untrusted publisher (the BEP-46 pointer resolves
// to an attacker-chosen infohash). The fetch cap is 32 MiB compressed, so
// 256 MiB is far above any legitimate index while keeping the decoded object
// graph (several times the JSON size) survivable on a small host.
const maxDecompressed = 256 << 20

var errTooLarge = errors.New("companion: decompressed payload exceeds safety cap")

// capReader errors (not EOF) once more than n bytes have been read, so an
// over-cap stream is rejected instead of being parsed as truncated JSON.
type capReader struct {
	r io.Reader
	n int64
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.n < 0 {
		return 0, errTooLarge
	}
	if int64(len(p)) > c.n+1 {
		p = p[:c.n+1]
	}
	n, err := c.r.Read(p)
	c.n -= int64(n)
	if c.n < 0 {
		return n, errTooLarge
	}
	return n, err
}

// Encode serialises a CompanionIndex to gzip(JSON). It force-sets Format and
// Version (caller values are overwritten by design) and normalises a nil
// Torrents to the empty slice so the JSON carries "torrents":[] never
// "torrents":null — subscribers rely on this.
func Encode(idx CompanionIndex) ([]byte, error) {
	idx.Format = FormatName
	idx.Version = FormatVersion
	if idx.Torrents == nil {
		idx.Torrents = []TorrentRecord{}
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if err := json.NewEncoder(gz).Encode(idx); err != nil {
		_ = gz.Close()
		return nil, fmt.Errorf("companion: encode json: %w", err)
	}
	if err := gz.Close(); err != nil {
		return nil, fmt.Errorf("companion: close gzip: %w", err)
	}
	return buf.Bytes(), nil
}

// Decode parses a gzip(JSON) companion payload retrieved from an untrusted
// publisher. It bounds the decompressed size, then refuses an unknown format or
// version BEFORE trusting the records. A nil Torrents is normalised to empty.
func Decode(r io.Reader) (CompanionIndex, error) { return decodeCapped(r, maxDecompressed) }

func decodeCapped(r io.Reader, limit int64) (CompanionIndex, error) {
	var out CompanionIndex
	gz, err := gzip.NewReader(r)
	if err != nil {
		return out, fmt.Errorf("companion: open gzip: %w", err)
	}
	defer gz.Close()
	// Stream-decode: no second full copy of the JSON beside the object graph.
	if err := json.NewDecoder(&capReader{r: gz, n: limit}).Decode(&out); err != nil {
		if errors.Is(err, errTooLarge) {
			return CompanionIndex{}, err
		}
		return out, fmt.Errorf("companion: parse json: %w", err)
	}
	if out.Format != FormatName {
		return out, fmt.Errorf("companion: bad format %q, want %q", out.Format, FormatName)
	}
	if out.Version != FormatVersion {
		return out, fmt.Errorf("companion: unsupported version %d, this build understands %d", out.Version, FormatVersion)
	}
	if out.Torrents == nil {
		out.Torrents = []TorrentRecord{}
	}
	return out, nil
}
