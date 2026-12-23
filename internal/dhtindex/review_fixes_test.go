package dhtindex

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/swartznet/swartznet/contracts/dhtschema"
)

// Refresh must re-put keywords published well under MinPutInterval ago (else
// they skip a pass and lapse past the 2h TTL), oldest first.
func TestLegacyRefreshIgnoresMinPutIntervalAndGoesOldestFirst(t *testing.T) {
	t.Parallel()
	b, put, _ := newLegacyForTest(t, 55*time.Minute)
	ih := bytes.Repeat([]byte{1}, 20)
	now := time.Now()
	for kw, ago := range map[string]time.Duration{"aaa": 30 * time.Minute, "bbb": 50 * time.Minute, "ccc": 10 * time.Minute} {
		if _, err := b.manifest.AddHit(kw, dhtschema.KeywordHit{IH: ih}); err != nil {
			t.Fatal(err)
		}
		b.manifest.MarkPublished(kw, now.Add(-ago))
	}
	if err := b.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(put.salts, ","); got != "bbb,aaa,ccc" {
		t.Fatalf("put order = %q, want bbb,aaa,ccc", got)
	}
}

const cjk27 = "一二三四五六七八九十一二三四五六七八九十一二三四五六七" // 81 bytes, one token

func TestOversizeTokenNotPublishedNorQueried(t *testing.T) {
	t.Parallel()
	b, put, _ := newLegacyForTest(t, 0)
	p := NewPublisher(b, PublisherOptions{}, discardLog())
	p.handleTask(context.Background(), PublishTask{InfoHash: bytes.Repeat([]byte{4}, 20), Name: cjk27 + " ubuntu server"})
	kws := b.manifest.Keywords()
	if len(kws) == 0 {
		t.Fatal("nothing published")
	}
	for _, k := range kws {
		if len(k) > dhtschema.MaxSaltBytes {
			t.Fatalf("manifest holds %d-byte keyword", len(k))
		}
	}
	if put.count() != len(kws) {
		t.Errorf("puts = %d, keywords = %d", put.count(), len(kws))
	}
	// Legacy Publish alone must not persist an over-cap keyword either.
	_ = b.Publish(context.Background(), []string{cjk27}, dhtschema.KeywordHit{IH: bytes.Repeat([]byte{5}, 20)})
	for _, k := range b.manifest.Keywords() {
		if len(k) > dhtschema.MaxSaltBytes {
			t.Fatalf("Publish persisted %d-byte keyword", len(k))
		}
	}

	rec := &tokenRecorder{}
	lk := NewLookup(rec)
	var pub [32]byte
	pub[0] = 1
	lk.AddIndexer(pub, "x")
	if _, err := lk.Query(context.Background(), cjk27+" ubuntu"); err != nil {
		t.Fatal(err)
	}
	if rec.token != "ubuntu" {
		t.Fatalf("queried %q, want ubuntu", rec.token)
	}
}

type tokenRecorder struct {
	stubBackend
	token string
}

func (r *tokenRecorder) Lookup(_ context.Context, _ [32]byte, tok string) ([]dhtschema.KeywordHit, error) {
	r.token = tok
	return nil, nil
}

func TestRetractInvalidatesQueuedAndInflightTask(t *testing.T) {
	t.Parallel()
	b, put, _ := newLegacyForTest(t, 0)
	p := NewPublisher(b, PublisherOptions{}, discardLog())
	var ih [20]byte
	copy(ih[:], bytes.Repeat([]byte{6}, 20))
	p.Submit(PublishTask{InfoHash: ih[:], Name: "ubuntu server"})
	p.Retract(ih)
	p.handleTask(context.Background(), <-p.tasks)
	if len(b.manifest.Keywords()) != 0 || put.count() != 0 {
		t.Fatalf("retracted torrent re-published: kws=%v puts=%d", b.manifest.Keywords(), put.count())
	}
	// A re-add after the Retract is live again.
	p.Submit(PublishTask{InfoHash: ih[:], Name: "ubuntu server"})
	p.handleTask(context.Background(), <-p.tasks)
	if len(b.manifest.Keywords()) == 0 {
		t.Fatal("re-submitted torrent was dropped")
	}
	// In flight: Retract lands after the task's check but before Publish ends.
	task := PublishTask{InfoHash: ih[:], Name: "debian", seq: 1 << 40}
	p.mu.Lock()
	p.seq = task.seq
	p.mu.Unlock()
	hb := &retractDuringPublish{RecordBackend: b, p: p, ih: ih}
	p.backend = hb
	p.handleTask(context.Background(), task)
	if n := len(b.manifest.Keywords()); n != 0 {
		t.Fatalf("in-flight retract left %d keywords", n)
	}
}

type retractDuringPublish struct {
	RecordBackend
	p  *Publisher
	ih [20]byte
}

func (r *retractDuringPublish) Publish(ctx context.Context, kws []string, hit dhtschema.KeywordHit) error {
	err := r.RecordBackend.Publish(ctx, kws, hit)
	r.p.mu.Lock()
	r.p.retracted[string(r.ih[:])] = r.p.seq
	r.p.mu.Unlock()
	return err
}

func TestAddHitRefreshedHitMovesToBackAndSurvivesEviction(t *testing.T) {
	t.Parallel()
	m, _ := LoadOrCreateManifest("")
	n := 0
	for ; ; n++ {
		ih := bytes.Repeat([]byte{byte(n + 1)}, 20)
		m.AddHit("k", dhtschema.KeywordHit{IH: ih, N: "name"})
		if len(m.Snapshot()["k"].Hits) <= n { // first eviction happened
			break
		}
	}
	first := append([]byte(nil), m.Snapshot()["k"].Hits[0].IH...) // oldest survivor
	cnt, _ := m.AddHit("k", dhtschema.KeywordHit{IH: first, N: strings.Repeat("x", 300)})
	hits := m.Snapshot()["k"].Hits
	if cnt == 0 || !bytes.Equal(hits[len(hits)-1].IH, first) {
		t.Fatalf("refreshed hit not newest/present (count %d)", cnt)
	}
}
