package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/swartznet/swartznet/internal/config"
)

// TestSearchDirectJSONSchemaMatchesAPI is the regression for the two-schema bug:
// a direct (no-daemon) `search --json` must emit the SAME {"local":...} envelope
// as the daemon-routed path, not the old flat {"Total":...} shape — so a scripted
// consumer sees one stable schema regardless of whether a daemon is running.
func TestSearchDirectJSONSchemaMatchesAPI(t *testing.T) {
	t.Parallel()
	idxDir := filepath.Join(t.TempDir(), "idx")
	var stdout, stderr bytes.Buffer
	if code := cmdSearch([]string{"--index-dir", idxDir, "--json", "hello"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("bad json: %v\n%s", err, stdout.String())
	}
	if _, ok := got["local"]; !ok {
		t.Errorf("direct --json missing the 'local' key (schema drift from the daemon path): %s", stdout.String())
	}
	if _, ok := got["Total"]; ok {
		t.Errorf("direct --json still emits the old flat 'Total' schema")
	}
}

// TestSubcommandHelpExitsZero is the regression for the help exit code: a
// -h/--help request must exit 0 (not the usage code 2), consistent with the
// top-level `swartznet --help`; a genuine parse error still exits with the usage
// code.
func TestSubcommandHelpExitsZero(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--help"}, {"-h"}} {
		var out, errb bytes.Buffer
		if code := cmdSearch(args, &out, &errb); code != exitOK {
			t.Errorf("search %v exit = %d, want %d (help is not an error)", args, code, exitOK)
		}
	}
	var out, errb bytes.Buffer
	if code := cmdSearch([]string{"--nosuchflag"}, &out, &errb); code != exitUsage {
		t.Errorf("search --nosuchflag exit = %d, want %d", code, exitUsage)
	}
}

func TestSearchUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := cmdSearch(nil, &stdout, &stderr); code != exitUsage {
		t.Fatalf("no args: exit = %d", code)
	}
	if !strings.Contains(stderr.String(), "usage: swartznet search") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestStripMarks(t *testing.T) {
	if got := stripMarks("a <mark>b</mark> c"); got != "a b c" {
		t.Fatalf("stripMarks = %q", got)
	}
}

func TestSearchViaAPIRendersHits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"local":{"total":1,"hits":[{"doc_type":"torrent","infohash":"` + strings.Repeat("ab", 20) + `","name":"Some Book","size_bytes":1024,"score":1.5}]}}`))
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	var stdout, stderr bytes.Buffer
	// --signed-by forces the API path.
	code := cmdSearch([]string{"--api-addr", addr, "--signed-by", strings.Repeat("cd", 32), "book"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit = %d, stderr = %q", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{"Query: book", "Local: 1 hits", "=== LOCAL ===", "[torrent] Some Book"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestSearchViaAPIUnreachable(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := cmdSearch([]string{"--api-addr", "127.0.0.1:1", "--swarm", "book"}, &stdout, &stderr)
	if code != exitRuntime {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "swartznet: cannot reach the daemon at 127.0.0.1:1") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestSearchViaAPIJSONPassthrough(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"local":{"total":0,"hits":[]}}`))
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	var stdout, stderr bytes.Buffer
	if code := cmdSearch([]string{"--api-addr", addr, "--dht", "--json", "x"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	var got map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("not valid json: %v\n%s", err, stdout.String())
	}
}

func TestIndexToggleUsageAndValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"bad arity", []string{"onlyone"}, "swartznet index"},
		{"bad infohash", []string{"nothex", "on"}, "infohash must be 40 hex characters"},
		{"bad mode", []string{strings.Repeat("ab", 20), "maybe"}, "mode must be 'on' or 'off'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := cmdIndex(tc.args, &stdout, &stderr); code != exitUsage {
				t.Fatalf("exit = %d, want 2", code)
			}
			if !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tc.want)
			}
		})
	}
}

func TestIndexToggleSuccess(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := new(bytes.Buffer)
		_, _ = b.ReadFrom(r.Body)
		gotBody = b.String()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	ih := strings.Repeat("ab", 20)
	var stdout, stderr bytes.Buffer
	if code := cmdIndex([]string{"--api-addr", addr, ih, "off"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit = %d, stderr = %q", code, stderr.String())
	}
	if !strings.Contains(gotBody, `"enabled":false`) {
		t.Fatalf("request body = %q", gotBody)
	}
	if !strings.Contains(stdout.String(), "indexing off: "+ih) {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestIndexStatsRendered(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"dir_bytes":2048,"doc_count":5,"torrent_count":2,"content_count":3,"corpus_text_bytes":1000,"inflation_ratio":2.05}`))
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	var stdout, stderr bytes.Buffer
	if code := cmdIndex([]string{"--api-addr", addr}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	for _, want := range []string{"documents:      5", "2 torrents, 3 content", "inflation:      2.05x"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("stdout lacks %q:\n%s", want, stdout.String())
		}
	}
}

// TestSearchAcceptsFlagsAfterQuery pins the serving-#2 fix: a flag placed after
// the free-form query (`search ubuntu notes --json`) must be parsed as a flag,
// not folded into the query text. Raw fs.Parse stops at the first non-flag arg,
// so before the fix `--json` became part of the searched string and the output
// mode stayed text. The positional-tolerant parser returns the query words and
// applies the flag regardless of order.
func TestSearchAcceptsFlagsAfterQuery(t *testing.T) {
	t.Parallel()
	idxDir := filepath.Join(t.TempDir(), "idx")
	var stdout, stderr bytes.Buffer
	// A query word FIRST, --json LAST. Before the fix this searched for the
	// literal string "ubuntu --json" and emitted TEXT; with the fix it
	// emits the JSON envelope.
	if code := cmdSearch([]string{"--index-dir", idxDir, "ubuntu", "--json"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("--json after the query was not honored (output is not JSON):\n%s", stdout.String())
	}
	if _, ok := got["local"]; !ok {
		t.Errorf("JSON envelope missing 'local': %s", stdout.String())
	}
}

// TestSearchNoIndexDoesNotCreateIt pins the S8 fix: a read-only `search` against
// a not-yet-existing index dir must report the empty result WITHOUT creating the
// index directory as a side effect (a fresh machine's `swartznet search <query>`
// used to build an empty Bleve index before saying "no results").
func TestSearchNoIndexDoesNotCreateIt(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	idxDir := filepath.Join(base, "idx") // does NOT exist
	var stdout, stderr bytes.Buffer
	if code := cmdSearch([]string{"--index-dir", idxDir, "hello"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if _, err := os.Stat(idxDir); !os.IsNotExist(err) {
		t.Fatalf("search created the index dir as a side effect (stat err=%v)", err)
	}
	if !strings.Contains(stdout.String(), "no local index yet") {
		t.Fatalf("expected the no-local-index notice, got:\n%s", stdout.String())
	}
}

// TestSearchDaemonUpRoutesViaAPIWithoutLockProbe pins the S9 fix: a plain
// `search` (no --swarm/--dht/--signed-by) against a RUNNING daemon must route
// through the API immediately — NOT first pay the 3s index-lock timeout. The
// fake server answers /healthz (so daemonHealthy is true) and /search; the test
// asserts the search hit is returned AND that the whole call finishes well under
// the 3s lock-probe budget (a lock-probe-first implementation would stall).
func TestSearchDaemonUpRoutesViaAPIWithoutLockProbe(t *testing.T) {
	var healthHits, searchHits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			atomic.AddInt32(&healthHits, 1)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"ok":true}`))
		case "/search":
			atomic.AddInt32(&searchHits, 1)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"local":{"total":1,"hits":[{"doc_type":"torrent","infohash":"` + strings.Repeat("ab", 20) + `","name":"Fast Book","size_bytes":10,"score":2}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	// An index dir that DOES exist but would be locked-openable — the point is
	// the daemon-up path must not even try to open it.
	// It is the DEFAULT index: an explicit --index-dir skips the daemon.
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	idxDir := config.Default().IndexDir
	if err := os.MkdirAll(idxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(idxDir, "index_meta.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	var stdout, stderr bytes.Buffer
	code := cmdSearch([]string{"--api-addr", addr, "book"}, &stdout, &stderr)
	elapsed := time.Since(start)

	if code != exitOK {
		t.Fatalf("exit = %d, stderr = %q", code, stderr.String())
	}
	if atomic.LoadInt32(&healthHits) == 0 {
		t.Error("daemon health was never probed — the S9 pre-probe did not run")
	}
	if atomic.LoadInt32(&searchHits) == 0 {
		t.Error("daemon /search was never called — the daemon-up path did not route via the API")
	}
	if !strings.Contains(stdout.String(), "Fast Book") {
		t.Errorf("expected the API-rendered hit, got:\n%s", stdout.String())
	}
	// A lock-probe-first implementation would block ~3s here; assert it didn't.
	if elapsed > 2*time.Second {
		t.Errorf("search took %v — the 3s lock probe ran despite a healthy daemon", elapsed)
	}
}

// TestDaemonHealthy pins the pre-probe helper directly.
func TestDaemonHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	if !daemonHealthy(strings.TrimPrefix(srv.URL, "http://")) {
		t.Error("daemonHealthy = false for a healthy server, want true")
	}
	if daemonHealthy("127.0.0.1:1") {
		t.Error("daemonHealthy = true for an unreachable addr, want false")
	}
	if daemonHealthy("") {
		t.Error("daemonHealthy = true for empty addr, want false")
	}
}
