package companion

import (
	"bytes"
	"context"
	"crypto/sha1"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/anacrolix/torrent/metainfo"

	"github.com/swartznet/swartznet/internal/indexer"
)

type pathSeeder struct {
	mu    sync.Mutex
	paths map[[20]byte]string
	mis   map[[20]byte]*metainfo.MetaInfo
}

func (s *pathSeeder) SeedMetaInfo(mi *metainfo.MetaInfo, path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.paths == nil {
		s.paths, s.mis = map[[20]byte]string{}, map[[20]byte]*metainfo.MetaInfo{}
	}
	ih := [20]byte(mi.HashInfoBytes())
	s.paths[ih], s.mis[ih] = path, mi
	return nil
}
func (s *pathSeeder) DropTorrent(ih [20]byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.paths, ih)
	return nil
}

type failSecondPutter struct {
	n int
}

func (p *failSecondPutter) PutInfohashPointer(context.Context, []byte, [20]byte) error {
	p.n++
	if p.n == 2 {
		return errors.New("offline")
	}
	return nil
}

// TestFailedPutKeepsAdvertisedSeedServable: a failed pointer put after a content
// change must leave the file backing the still-advertised infohash intact.
func TestFailedPutKeepsAdvertisedSeedServable(t *testing.T) {
	t.Parallel()
	pub := keypair(9)
	src := &fakeCorpus{torrents: []indexer.TorrentDoc{{InfoHash: strings.Repeat("c", 40), Name: "x", FilePaths: []string{"a"}}}}
	seeder := &pathSeeder{}
	opts := DefaultPublisherOptions()
	opts.Dir = t.TempDir()
	opts.PublisherKey = pub
	opts.MinInterval = 0
	p, err := NewPublisher(src, &failSecondPutter{}, seeder, opts, discardLog())
	if err != nil {
		t.Fatal(err)
	}
	p.refreshOnce(context.Background())
	p.mu.Lock()
	adv := p.lastSeededIH
	p.mu.Unlock()
	src.torrents[0].Name = "y"
	p.refreshOnce(context.Background()) // put fails

	seeder.mu.Lock()
	path, mi := seeder.paths[adv], seeder.mis[adv]
	seeder.mu.Unlock()
	if path == "" {
		t.Fatal("advertised seed was dropped")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("backing file of advertised seed gone: %v", err)
	}
	info, err := mi.UnmarshalInfo()
	if err != nil {
		t.Fatal(err)
	}
	if h := sha1.Sum(data); string(h[:]) != string(info.Pieces[:20]) {
		t.Fatal("backing file no longer matches the advertised infohash's pieces")
	}
	ents, _ := os.ReadDir(opts.Dir)
	n := 0
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".json.gz") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d payload files left, want 1 (orphan not swept)", n)
	}
}

// TestDecodeRejectsOverCap: an over-cap decompressed stream is rejected with
// the cap error, not parsed.
func TestDecodeRejectsOverCap(t *testing.T) {
	t.Parallel()
	payload, err := Encode(CompanionIndex{Torrents: []TorrentRecord{{InfoHash: strings.Repeat("a", 40), Name: strings.Repeat("n", 4096)}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeCapped(bytes.NewReader(payload), 1024); !errors.Is(err, errTooLarge) {
		t.Fatalf("err = %v, want errTooLarge", err)
	}
	if _, err := decodeCapped(bytes.NewReader(payload), 1<<20); err != nil {
		t.Fatalf("under cap: %v", err)
	}
}
