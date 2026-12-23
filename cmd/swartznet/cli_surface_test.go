package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/swartznet/swartznet/internal/indexer"
)

// helpInvocations is every command and subcommand that owns a FlagSet or help
// screen, the way a user would ask for it.
var helpInvocations = [][]string{
	{"add"}, {"create"}, {"status"}, {"files"}, {"search"}, {"index"},
	{"trust"}, {"trust", "list"}, {"trust", "add"}, {"trust", "remove"},
	{"confirm"}, {"flag"}, {"crawl-probe"}, {"crawl"},
	{"companion"}, {"companion", "status"}, {"companion", "follow"},
	{"companion", "unfollow"}, {"companion", "refresh"},
	{"aggregate"}, {"aggregate", "build"}, {"aggregate", "inspect"}, {"aggregate", "find"},
}

func runCLI(args ...string) (code int, stdout, stderr string) {
	var o, e bytes.Buffer
	code = run(args, &o, &e)
	return code, o.String(), e.String()
}

// Every `case` in run() must be listed in --help and vice versa.
func TestUsageAndDispatchListSameCommands(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	body = body[strings.Index(body, "func run("):strings.Index(body, "func printUsage(")]
	cased := map[string]bool{}
	for _, m := range regexp.MustCompile(`case "([a-z-]+)"`).FindAllStringSubmatch(body, -1) {
		cased[m[1]] = true
	}
	for _, meta := range []string{"help", "version"} { // meta commands, listed too
		if !cased[meta] {
			t.Errorf("run() lost %q", meta)
		}
	}
	var out bytes.Buffer
	printUsage(&out)
	usage := out.String()
	listed := map[string]bool{}
	cmds := usage[strings.Index(usage, "Commands:"):strings.Index(usage, "Flags for 'add'")]
	for _, m := range regexp.MustCompile(`(?m)^  ([a-z][a-z-]*)\b`).FindAllStringSubmatch(cmds, -1) {
		listed[m[1]] = true
	}
	for c := range cased {
		if !listed[c] {
			t.Errorf("command %q is dispatched but missing from --help", c)
		}
	}
	for c := range listed {
		if !cased[c] {
			t.Errorf("command %q is in --help but not dispatched", c)
		}
	}
	if len(listed) < 15 {
		t.Errorf("parsed only %d commands from usage: %v", len(listed), listed)
	}
}

// Each command routes (never "unknown command") and `<cmd> --help` exits 0
// with a runnable example.
func TestEveryCommandHelpHasExampleAndExitsZero(t *testing.T) {
	for _, inv := range helpInvocations {
		t.Run(strings.Join(inv, " "), func(t *testing.T) {
			code, stdout, stderr := runCLI(append(append([]string{}, inv...), "--help")...)
			all := stdout + stderr
			if strings.Contains(all, "unknown command") || strings.Contains(all, "unknown subcommand") {
				t.Fatalf("not routed: %s", all)
			}
			if code != exitOK {
				t.Fatalf("exit %d, want 0: %s", code, all)
			}
			if !strings.Contains(all, "xample") {
				t.Errorf("help has no example:\n%s", all)
			}
		})
	}
}

// Every flag any command defines must be named by the top-level --help.
func TestEveryFlagAppearsInTopLevelHelp(t *testing.T) {
	var top bytes.Buffer
	printUsage(&top)
	flagLine := regexp.MustCompile(`(?m)^  -([a-z][a-z0-9-]*)`)
	for _, inv := range helpInvocations {
		_, stdout, stderr := runCLI(append(append([]string{}, inv...), "--help")...)
		for _, m := range flagLine.FindAllStringSubmatch(stdout+stderr, -1) {
			if !strings.Contains(top.String(), "-"+m[1]) {
				t.Errorf("%s: flag -%s is not in the top-level --help", strings.Join(inv, " "), m[1])
			}
		}
	}
}

// Flags after a positional, and words after a boolean flag, must keep working
// through the real command.
func TestSearchFlagsAfterQueryAndBoolBeforeWord(t *testing.T) {
	dir := t.TempDir()
	idx, err := indexer.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	idx.Close()
	code, out, errOut := runCLI("search", "new", "ubuntu", "--limit", "5", "--index-dir", dir)
	if code != exitOK || !strings.Contains(out, "Query: new ubuntu\n") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	code, out, _ = runCLI("search", "--json", "new", "ubuntu", "--index-dir", dir)
	var env map[string]any
	if code != exitOK || json.Unmarshal([]byte(out), &env) != nil || env["local"] == nil {
		t.Fatalf("--json before words: exit %d out %q", code, out)
	}
}

// An explicit --index-dir must never be answered by the daemon's own index.
func TestSearchExplicitIndexDirLockedFailsInsteadOfFallingBack(t *testing.T) {
	old := indexOpenTimeout
	indexOpenTimeout = 100 * time.Millisecond
	defer func() { indexOpenTimeout = old }()

	var hits int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		_, _ = io.WriteString(w, `{"local":{"total":0,"hits":[]}}`)
	}))
	defer srv.Close()

	dir := t.TempDir()
	held, err := indexer.Open(dir) // single-writer lock, like a running daemon
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	code, _, stderr := runCLI("search", "x", "--index-dir", dir, "--api-addr", strings.TrimPrefix(srv.URL, "http://"))
	if code != exitRuntime || !strings.Contains(stderr, "locked") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	mu.Lock()
	defer mu.Unlock()
	if hits != 0 {
		t.Fatalf("daemon was queried %d time(s) despite an explicit --index-dir", hits)
	}
}

// Bleve pre-escapes fragments; the CLI must show the real characters.
func TestEmitSearchTextUnescapesFragments(t *testing.T) {
	resp := &indexer.SearchResponse{Total: 1, Hits: []indexer.SearchHit{{
		DocType: "content", InfoHash: strings.Repeat("a", 40), FilePath: "f.txt",
		Fragments: map[string][]string{"text": {"don&#39;t stop &amp; <mark>ubuntu</mark> &lt;b&gt;"}},
	}}}
	var out bytes.Buffer
	emitSearchText(&out, "ubuntu", resp)
	if !strings.Contains(out.String(), "don't stop & ubuntu <b>") {
		t.Fatalf("fragment not unescaped:\n%s", out.String())
	}
	if strings.Contains(out.String(), "&#39;") || strings.Contains(out.String(), "&amp;") {
		t.Fatalf("entities leaked:\n%s", out.String())
	}
}

func TestTrustAddListRemoveThroughRun(t *testing.T) {
	file := filepath.Join(t.TempDir(), "trust.json")
	pub := strings.ToUpper(strings.Repeat("ab", 32))
	// File flag AFTER the positionals: the original two-pass parser bug.
	code, out, errOut := runCLI("trust", "add", pub, "my", "label", "--file", file)
	if code != exitOK {
		t.Fatalf("add: exit %d %s %s", code, out, errOut)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	lower := strings.ToLower(pub)
	if !strings.Contains(string(raw), lower) || strings.Contains(string(raw), pub) {
		t.Fatalf("trust.json must hold the lowercase key: %s", raw)
	}
	code, out, _ = runCLI("trust", "list", "--json", "--file", file)
	if code != exitOK || !strings.Contains(out, lower) || !strings.Contains(out, "my label") {
		t.Fatalf("list: %d %s", code, out)
	}
	code, _, errOut = runCLI("trust", "remove", pub, "--file", file)
	if code != exitOK {
		t.Fatalf("remove: %d %s", code, errOut)
	}
	_, out, _ = runCLI("trust", "list", "--json", "--file", file)
	if strings.Contains(out, lower) {
		t.Fatalf("still trusted after remove: %s", out)
	}
	if code, _, _ := runCLI("trust", "add", "--file", file); code != exitUsage {
		t.Errorf("trust add without pubkey: exit %d", code)
	}
}

type apiCall struct{ method, path, body string }

func recordingAPI(t *testing.T, reply string) (addr string, calls *[]apiCall) {
	t.Helper()
	var mu sync.Mutex
	rec := &[]apiCall{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		*rec = append(*rec, apiCall{r.Method, r.URL.Path, string(b)})
		mu.Unlock()
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://"), rec
}

func TestFilesConfirmFlagIndexThroughRun(t *testing.T) {
	const ih = "0123456789abcdef0123456789abcdef01234567"
	addr, calls := recordingAPI(t, `{"files":[{"index":0,"display_path":"a.txt","length":5,"priority":"normal"}],"infohash":"`+ih+`","indexers_confirmed":2,"indexers_flagged":1}`)

	// Flag BEFORE the infohash and the priority words after it.
	if code, _, e := runCLI("files", "--api-addr", addr, ih, "3", "high"); code != exitOK {
		t.Fatalf("files set: %d %s", code, e)
	}
	if code, out, e := runCLI("files", ih, "--api-addr", addr); code != exitOK || !strings.Contains(out, "a.txt") {
		t.Fatalf("files list: %d %q %s", code, out, e)
	}
	if code, out, _ := runCLI("confirm", strings.ToUpper(ih), "--api-addr", addr); code != exitOK || !strings.Contains(out, "boosted 2") {
		t.Fatalf("confirm: %d %q", code, out)
	}
	if code, out, _ := runCLI("flag", ih, "--api-addr", addr); code != exitOK || !strings.Contains(out, "demoted 1") {
		t.Fatalf("flag: %d %q", code, out)
	}
	if code, _, e := runCLI("index", ih, "off", "--api-addr", addr); code != exitOK {
		t.Fatalf("index toggle: %d %s", code, e)
	}
	want := []apiCall{
		{"POST", "/torrents/" + ih + "/files/3/priority", `{"priority":"high"}`},
		{"GET", "/torrents/" + ih + "/files", ""},
		{"POST", "/confirm", `{"infohash":"` + ih + `"}`},
		{"POST", "/flag", `{"infohash":"` + ih + `"}`},
		{"POST", "/torrents/" + ih + "/indexing", `{"enabled":false}`},
	}
	if len(*calls) != len(want) {
		t.Fatalf("calls = %+v", *calls)
	}
	for i, w := range want {
		if (*calls)[i] != w {
			t.Errorf("call %d = %+v, want %+v", i, (*calls)[i], w)
		}
	}
}
