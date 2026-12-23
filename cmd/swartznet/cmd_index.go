package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/swartznet/swartznet/internal/httpapi"
)

// cmdIndex reports index stats (no args), toggles per-torrent indexing
// (<infohash> on|off), or settles torrents of unknown privacy (unmarked,
// <infohash> public|private).
func cmdIndex(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("index", flag.ContinueOnError)
	fs.SetOutput(stderr)
	setHelp(fs, "index [unmarked | <infohash> on|off|public|private] [--api-addr <addr>] [--json]", `Show the running daemon's index statistics, or change one torrent.

  index                        index statistics
  index <infohash> on|off      turn indexing of a torrent on or off
  index unmarked               list torrents indexed by an old version, whose
                               privacy is unknown: you can find them, but they
                               are never shared with other nodes
  index <infohash> public      share a listed torrent (only if you know it is not
                               from a private tracker; you can switch it to private
                               later, but not recall what was already shared)
  index <infohash> private     never share it (final)`, `swartznet index unmarked`)
	apiAddr := fs.String("api-addr", "localhost:7654", "address of the running swartznet HTTP API")
	asJSON := fs.Bool("json", false, "emit JSON instead of text")
	pos, err := parseFlagsAllowingLeadingPositionals(fs, args)
	if err != nil {
		return parseErrExit(err)
	}
	switch len(pos) {
	case 1:
		if pos[0] == "unmarked" {
			return indexUnmarked(*apiAddr, *asJSON, stdout, stderr)
		}
		return indexUsage(stderr)
	case 0:
		return indexStats(*apiAddr, *asJSON, stdout, stderr)
	case 2:
		if m := strings.ToLower(pos[1]); m == "public" || m == "private" {
			return indexPrivacy(*apiAddr, pos[0], m == "private", stdout, stderr)
		}
		return indexToggle(*apiAddr, pos[0], pos[1], stdout, stderr)
	default:
		return indexUsage(stderr)
	}
}

func indexUsage(stderr io.Writer) int {
	fmt.Fprintln(stderr, "usage: swartznet index                            # show index stats")
	fmt.Fprintln(stderr, "       swartznet index <infohash> on|off          # toggle per-torrent indexing")
	fmt.Fprintln(stderr, "       swartznet index unmarked                   # list torrents of unknown privacy")
	fmt.Fprintln(stderr, "       swartznet index <infohash> public|private  # settle one of them")
	return exitUsage
}

// indexCall sends one request to the daemon and returns the 200 body, or false
// after reporting the problem.
func indexCall(method, apiAddr, path string, body []byte, stderr io.Writer) ([]byte, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://"+apiAddr+path, bytes.NewReader(body))
	if err != nil {
		reportRunErr(err, stderr)
		return nil, false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintf(stderr, "swartznet: cannot reach the daemon at %s (%v)\n", apiAddr, err)
		return nil, false
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		reportRunErr(err, stderr)
		return nil, false
	}
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "swartznet: %s\n", strings.TrimSpace(string(raw)))
		return nil, false
	}
	return raw, true
}

func indexUnmarked(apiAddr string, asJSON bool, stdout, stderr io.Writer) int {
	raw, ok := indexCall(http.MethodGet, apiAddr, "/index/unmarked", nil, stderr)
	if !ok {
		return exitRuntime
	}
	if asJSON {
		stdout.Write(raw)
		return exitOK
	}
	var res httpapi.UnmarkedResponse
	if err := json.Unmarshal(raw, &res); err != nil {
		return reportRunErr(err, stderr)
	}
	if len(res.Torrents) == 0 {
		fmt.Fprintln(stdout, "no torrents of unknown privacy")
		return exitOK
	}
	for _, t := range res.Torrents {
		fmt.Fprintf(stdout, "%s  %10s  %q\n", t.InfoHash, humanBytes(t.SizeBytes), t.Name)
	}
	fmt.Fprintf(stdout, "%d torrent(s) not shared: privacy unknown. Settle each with: swartznet index <infohash> public|private\n", len(res.Torrents))
	return exitOK
}

func indexPrivacy(apiAddr, ihArg string, private bool, stdout, stderr io.Writer) int {
	ih := strings.ToLower(strings.TrimSpace(ihArg))
	if !validInfoHash(ih) {
		fmt.Fprintln(stderr, "swartznet: infohash must be 40 hex characters")
		return exitUsage
	}
	body, _ := json.Marshal(httpapi.PrivacyRequest{InfoHash: ih, Private: &private})
	if _, ok := indexCall(http.MethodPost, apiAddr, "/index/privacy", body, stderr); !ok {
		return exitRuntime
	}
	if private {
		fmt.Fprintf(stdout, "private, never shared: %s\n", ih)
	} else {
		fmt.Fprintf(stdout, "public, shared with other nodes: %s\n", ih)
	}
	return exitOK
}

func indexStats(apiAddr string, asJSON bool, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+apiAddr+"/index/stats", nil)
	if err != nil {
		return reportRunErr(err, stderr)
	}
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
	var st httpapi.IndexStats
	if err := json.Unmarshal(raw, &st); err != nil {
		return reportRunErr(err, stderr)
	}
	fmt.Fprintln(stdout, "Local index (Layer L):")
	fmt.Fprintf(stdout, "  documents:      %d  (%d torrents, %d content chunks)\n", st.DocCount, st.TorrentCount, st.ContentCount)
	fmt.Fprintf(stdout, "  index size:     %s\n", humanBytes(st.DirBytes))
	fmt.Fprintf(stdout, "  corpus text:    %s\n", humanBytes(st.CorpusTextBytes))
	fmt.Fprintf(stdout, "  inflation:      %.2fx\n", st.InflationRatio)
	return exitOK
}

func indexToggle(apiAddr, ihArg, modeArg string, stdout, stderr io.Writer) int {
	ih := strings.ToLower(strings.TrimSpace(ihArg))
	if !validInfoHash(ih) {
		fmt.Fprintln(stderr, "swartznet: infohash must be 40 hex characters")
		return exitUsage
	}
	var enabled bool
	switch strings.ToLower(strings.TrimSpace(modeArg)) {
	case "on", "true", "1", "yes":
		enabled = true
	case "off", "false", "0", "no":
		enabled = false
	default:
		fmt.Fprintln(stderr, "swartznet: mode must be 'on' or 'off'")
		return exitUsage
	}

	body, _ := json.Marshal(map[string]bool{"enabled": enabled})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("http://%s/torrents/%s/indexing", apiAddr, ih), bytes.NewReader(body))
	if err != nil {
		return reportRunErr(err, stderr)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintf(stderr, "swartznet: cannot reach the daemon at %s (%v)\n", apiAddr, err)
		return exitRuntime
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		fmt.Fprintf(stderr, "swartznet: api status %d: %s\n", resp.StatusCode, b)
		return exitRuntime
	}
	if enabled {
		fmt.Fprintf(stdout, "indexing on: %s\n", ih)
	} else {
		fmt.Fprintf(stdout, "indexing off: %s\n", ih)
	}
	return exitOK
}
