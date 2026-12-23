package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/swartznet/swartznet/internal/config"
	"github.com/swartznet/swartznet/internal/httpapi"
	"github.com/swartznet/swartznet/internal/indexer"
)

// cmdSearch searches Layer L. It runs against the daemon's HTTP API when any
// networked layer (--swarm/--dht) or the --signed-by filter is requested;
// otherwise it opens the Bleve index directly (works with no daemon running),
// and if that index is locked by a running daemon it transparently falls back
// to a local-only search routed through that daemon — so a plain `search
// <query>` works in both cases.
func cmdSearch(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	fs.SetOutput(stderr)
	setHelp(fs, "search [flags] <query...>", "Full-text search the local index (Layer L). Works with or without a running\ndaemon. --signed-by, --swarm and --dht route through the daemon; --swarm and\n--dht add their own results in separate blocks and never merge with Layer L.", `swartznet search --limit 5 --json ubuntu iso`)
	indexDir := fs.String("index-dir", "", "path to the Bleve index (default: ~/.local/share/swartznet/index)")
	limit := fs.Int("limit", 20, "max results")
	asJSON := fs.Bool("json", false, "emit JSON instead of text")
	signedBy := fs.String("signed-by", "", "restrict local results to torrents signed by this 64-char hex pubkey")
	apiAddr := fs.String("api-addr", "localhost:7654", "address of the running swartznet HTTP API")
	swarm := fs.Bool("swarm", false, "also query connected peers (Layer S)")
	dht := fs.Bool("dht", false, "also query the DHT keyword index (Layer D)")
	swarmTimeout := fs.Int("swarm-timeout-ms", 2000, "Layer-S timeout")
	dhtTimeout := fs.Int("dht-timeout-ms", 5000, "Layer-D timeout")
	pos, err := parseFlagsAllowingLeadingPositionals(fs, args)
	if err != nil {
		return parseErrExit(err)
	}
	if len(pos) == 0 {
		fmt.Fprintln(stderr, "usage: swartznet search [--limit N] [--json] [--swarm] [--dht] <query...>")
		return exitUsage
	}
	query := strings.Join(pos, " ")

	// --signed-by/--swarm/--dht require the shared JSON shape, so they route
	// through the daemon API.
	if *swarm || *dht || *signedBy != "" {
		return searchViaAPI(*apiAddr, query, *limit, *signedBy, *swarm, *dht, *swarmTimeout, *dhtTimeout, *asJSON, stdout, stderr)
	}
	return searchDirect(*apiAddr, *indexDir, query, *limit, *swarmTimeout, *dhtTimeout, *asJSON, stdout, stderr)
}

func searchDirect(apiAddr, indexDir, query string, limit, swarmTimeout, dhtTimeout int, asJSON bool, stdout, stderr io.Writer) int {
	cfg := config.Default()
	if indexDir != "" {
		cfg.IndexDir = indexDir
	}
	// A read-only query must NOT create the index as a side effect: on a fresh
	// machine `swartznet search <query>` would otherwise open (and build) an
	// empty Bleve index at the default path before reporting "no results" —
	// surprising, and it leaves a directory behind for a command that changed
	// nothing. If the index dir does not exist yet, there is nothing to search,
	// so report the empty result directly without touching the disk.
	if !indexDirExists(cfg.IndexDir) {
		return reportNoLocalIndex(query, asJSON, stdout, stderr)
	}
	// Bleve's on-disk index is single-writer: a running daemon holds the lock
	// and a direct open would block forever. Bound the open; if it times out a
	// daemon is holding the index, so fall back to a LOCAL-only search routed
	// through that daemon — this way `search <query>` works whether or not a
	// daemon is running, instead of failing in the common (daemon-up) case.
	//
	// The daemon-up case is the COMMON one, and probing the lock first made
	// every such search pay the full open timeout (3s) before falling back.
	// Probe the daemon FIRST with a short health check: when it answers, route
	// straight to it (no lock probe, no 3s wait). When it does NOT answer, no
	// daemon holds the index, so open it directly (fast path, no timeout). Only
	// a daemon that is up-but-unreachable via the API falls through to the
	// bounded lock probe, preserving the original safety net.
	//
	// An explicit --index-dir names THAT index, so it never takes this path.
	if indexDir == "" && daemonHealthy(apiAddr) {
		return searchViaAPI(apiAddr, query, limit, "", false, false, swarmTimeout, dhtTimeout, asJSON, stdout, stderr)
	}
	idx, err := openIndexWithTimeout(cfg.IndexDir, indexOpenTimeout)
	if err != nil {
		if err == errIndexOpenTimeout {
			// An explicit --index-dir names THAT index; the daemon would
			// answer from its own, so fail instead of silently switching.
			if indexDir != "" {
				fmt.Fprintf(stderr, "swartznet: index %s is locked (a running daemon is probably using it); stop it or search without --index-dir\n", indexDir)
				return exitRuntime
			}
			return searchViaAPI(apiAddr, query, limit, "", false, false, swarmTimeout, dhtTimeout, asJSON, stdout, stderr)
		}
		return reportRunErr(err, stderr)
	}
	defer idx.Close()

	resp, err := idx.Search(indexer.SearchRequest{Query: query, Limit: limit, Highlight: true})
	if err != nil {
		return reportRunErr(err, stderr)
	}
	if asJSON {
		// Emit the SAME `{"local":{...}}` envelope the daemon-routed path emits,
		// so `search --json` yields ONE stable schema whether or not a daemon is
		// running (the lock-fallback routes through searchViaAPI, which dumps the
		// httpapi shape; a bare direct dump of indexer.SearchResponse would be a
		// different, incompatible schema for the identical invocation).
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(httpapi.SearchResponse{Local: toAPILocalBlock(*resp)})
		return exitOK
	}
	emitSearchText(stdout, query, resp)
	return exitOK
}

// toAPILocalBlock converts a direct indexer result into the httpapi local block,
// so the CLI's direct and daemon-routed --json outputs share one schema.
func toAPILocalBlock(r indexer.SearchResponse) httpapi.LocalBlock {
	hits := make([]httpapi.LocalHit, 0, len(r.Hits))
	for _, h := range r.Hits {
		hits = append(hits, httpapi.LocalHit{
			DocType:   h.DocType,
			InfoHash:  h.InfoHash,
			Name:      h.Name,
			SizeBytes: h.SizeBytes,
			FileIndex: h.FileIndex,
			FilePath:  h.FilePath,
			Mime:      h.Mime,
			Extractor: h.Extractor,
			Score:     h.Score,
			SignedBy:  h.SignedBy,
			Fragments: h.Fragments,
		})
	}
	return httpapi.LocalBlock{Total: r.Total, Hits: hits}
}

// indexOpenTimeout bounds a direct index open (a var so tests need not wait).
var indexOpenTimeout = 3 * time.Second

var errIndexOpenTimeout = fmt.Errorf("index open timed out")

// openIndexWithTimeout opens the Bleve index, giving up after d (the index
// is single-writer, so a running daemon holding the lock would otherwise
// block forever). A late successful open is closed so it can't leak.
func openIndexWithTimeout(dir string, d time.Duration) (*indexer.Index, error) {
	type result struct {
		idx *indexer.Index
		err error
	}
	ch := make(chan result, 1)
	go func() {
		idx, err := indexer.Open(dir)
		ch <- result{idx, err}
	}()
	select {
	case r := <-ch:
		return r.idx, r.err
	case <-time.After(d):
		go func() {
			if r := <-ch; r.idx != nil {
				_ = r.idx.Close()
			}
		}()
		return nil, errIndexOpenTimeout
	}
}

// daemonHealthy reports whether a daemon is answering the HTTP API at apiAddr,
// using a short-timeout GET /healthz. It is the cheap pre-probe that lets
// searchDirect route straight to a running daemon instead of first paying the
// 3s index-lock timeout: a healthy daemon means the index is locked by it, so
// the direct open would only ever time out. Any error (unreachable, non-200,
// timeout) reports false — the caller then falls back to opening the index
// directly, which is correct when no daemon is running.
func daemonHealthy(apiAddr string) bool {
	if apiAddr == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+apiAddr+"/healthz", nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	// Drain a bounded body so the connection can be reused, but never block.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	return resp.StatusCode == http.StatusOK
}

// reportNoLocalIndex emits the empty-result shape for a query run when the
// local index does not exist yet (a fresh machine). It deliberately does NOT
// create the index — a read-only `search` must not leave a directory behind.
// The output matches the existing "no results" text / JSON-envelope shapes so
// scripts and the web UI see one stable schema.
func reportNoLocalIndex(query string, asJSON bool, stdout, stderr io.Writer) int {
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(httpapi.SearchResponse{
			Local: httpapi.LocalBlock{Total: 0, Hits: []httpapi.LocalHit{}},
		})
		return exitOK
	}
	fmt.Fprintf(stdout, "Query: %s\n", query)
	fmt.Fprintln(stdout, "Total: 0 hits  (no local index yet)")
	fmt.Fprintln(stdout, "(no results — try `swartznet add <magnet>` to build up the local index)")
	return exitOK
}

// indexDirExists reports whether dir already holds a Bleve index (the sentinel
// marker). Mirrors indexer.indexDirExists so the CLI decides "nothing to search"
// without opening (and thereby creating) the index.
func indexDirExists(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, "index_meta.json"))
	return err == nil
}

func emitSearchText(w io.Writer, query string, resp *indexer.SearchResponse) {
	fmt.Fprintf(w, "Query: %s\n", query)
	fmt.Fprintf(w, "Total: %d hits  (returning %d, took %s)\n", resp.Total, len(resp.Hits), resp.Took)
	if len(resp.Hits) == 0 {
		fmt.Fprintln(w, "(no results — try `swartznet add <magnet>` to build up the local index)")
		return
	}
	for i, h := range resp.Hits {
		if h.DocType == "content" {
			fmt.Fprintf(w, "%3d. [content] score=%.3f  mime=%s  extractor=%s\n", i+1, h.Score, h.Mime, h.Extractor)
			fmt.Fprintf(w, "     %s  (%s)\n", h.FilePath, humanBytes(h.FileSize))
			fmt.Fprintf(w, "     in torrent: %s\n", h.InfoHash)
		} else {
			fmt.Fprintf(w, "%3d. [torrent] [%s] score=%.3f  files=%d  size=%s\n", i+1, h.InfoHash, h.Score, h.FileCount, humanBytes(h.SizeBytes))
			fmt.Fprintf(w, "     %s\n", h.Name)
			if len(h.Trackers) > 0 {
				line := "     tracker: " + h.Trackers[0]
				if more := len(h.Trackers) - 1; more > 0 {
					line += fmt.Sprintf(" (+%d more)", more)
				}
				fmt.Fprintln(w, line)
			}
		}
		if snip := firstFragment(h.Fragments); snip != "" {
			fmt.Fprintf(w, "     … %s\n", stripMarks(snip))
		}
	}
}

// firstFragment returns the first available highlighted fragment, preferring
// the content body.
func firstFragment(frags map[string][]string) string {
	for _, field := range []string{"text", "name", "files"} {
		if f := frags[field]; len(f) > 0 {
			return f[0]
		}
	}
	return ""
}

// stripMarks removes the <mark> wrappers for plain-text rendering. Bleve's
// HTML highlighter has already HTML-escaped the rest of the fragment, so it is
// unescaped here: a terminal shows "don't", not "don&#39;t".
func stripMarks(s string) string {
	s = strings.ReplaceAll(s, "<mark>", "")
	s = strings.ReplaceAll(s, "</mark>", "")
	return html.UnescapeString(s)
}

func searchViaAPI(apiAddr, query string, limit int, signedBy string, swarm, dht bool, swarmTimeout, dhtTimeout int, asJSON bool, stdout, stderr io.Writer) int {
	body, _ := json.Marshal(httpapi.SearchRequestBody{
		Q: query, Limit: limit, SignedBy: signedBy,
		Swarm: swarm, DHT: dht,
		SwarmTimeout: swarmTimeout, DHTTimeout: dhtTimeout,
		Highlight: true,
	})
	timeout := time.Duration(swarmTimeout+dhtTimeout+2000) * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+apiAddr+"/search", bytes.NewReader(body))
	if err != nil {
		return reportRunErr(err, stderr)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintf(stderr, "swartznet: cannot reach the daemon at %s (%v)\n", apiAddr, err)
		fmt.Fprintln(stderr, "start it with: swartznet add <magnet>")
		return exitRuntime
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fmt.Fprintf(stderr, "swartznet: api status %d: %s\n", resp.StatusCode, b)
		return exitRuntime
	}
	raw, _ := io.ReadAll(resp.Body)
	if asJSON {
		var pretty bytes.Buffer
		if json.Indent(&pretty, raw, "", "  ") == nil {
			stdout.Write(pretty.Bytes())
			fmt.Fprintln(stdout)
		} else {
			stdout.Write(raw)
		}
		return exitOK
	}
	var out httpapi.SearchResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return reportRunErr(err, stderr)
	}
	fmt.Fprintf(stdout, "Query: %s\n", query)
	fmt.Fprintf(stdout, "Local: %d hits\n\n", out.Local.Total)
	if len(out.Local.Hits) > 0 {
		fmt.Fprintln(stdout, "=== LOCAL ===")
		for i, h := range out.Local.Hits {
			if h.DocType == "content" {
				fmt.Fprintf(stdout, "%3d. [content] %s  (%s)  extractor=%s\n", i+1, h.FilePath, h.Mime, h.Extractor)
				fmt.Fprintf(stdout, "     infohash: %s  score=%.3f\n", h.InfoHash, h.Score)
			} else {
				fmt.Fprintf(stdout, "%3d. [torrent] %s\n", i+1, h.Name)
				fmt.Fprintf(stdout, "     infohash: %s  size=%s  score=%.3f\n", h.InfoHash, humanBytes(h.SizeBytes), h.Score)
			}
			if snip := firstFragment(h.Fragments); snip != "" {
				fmt.Fprintf(stdout, "     … %s\n", stripMarks(snip))
			}
		}
	}
	if out.Swarm != nil {
		fmt.Fprintf(stdout, "\n=== SWARM (Layer S) === asked=%d responded=%d\n", out.Swarm.Asked, out.Swarm.Responded)
		if out.Swarm.Error != "" {
			fmt.Fprintf(stdout, "     (error: %s)\n", out.Swarm.Error)
		}
		for i, h := range out.Swarm.Hits {
			fmt.Fprintf(stdout, "%3d. %s  %s  seeders=%d  sources=%d\n", i+1, h.InfoHash, h.Name, h.Seeders, len(h.Sources))
		}
	}
	if out.Dht != nil {
		fmt.Fprintf(stdout, "\n=== DHT (Layer D) === indexers=%d/%d\n", out.Dht.IndexersResponded, out.Dht.IndexersAsked)
		if out.Dht.Error != "" {
			fmt.Fprintf(stdout, "     (error: %s)\n", out.Dht.Error)
		}
		for i, h := range out.Dht.Hits {
			fmt.Fprintf(stdout, "%3d. %s  %s  seeders=%d  score=%.3f  sources=%d\n", i+1, h.InfoHash, h.Name, h.Seeders, h.Score, len(h.Sources))
		}
	}
	if len(out.Local.Hits) == 0 && out.Swarm == nil && out.Dht == nil {
		fmt.Fprintln(stdout, "(no results)")
	}
	return exitOK
}
