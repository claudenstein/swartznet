package httpapi

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	maxSearchQueryBytes = 1024
	// defaultSearchLimit is the limit applied when a request omits it. It is
	// deliberately 20 — the SAME default the CLI (`search --limit`), the GUI,
	// the web UI, and the indexer itself use — so "what happens when you omit
	// limit" is one consistent answer across every surface (the server once
	// defaulted to 50, a schema drift from the clients).
	defaultSearchLimit = 20
	maxSearchLimit     = 500
)

const (
	searchWriteMargin = 5 * time.Second
	maxSearchWriteMS  = 60_000 // ceiling on a client-requested budget
)

// searchWriteBudget is the longest the networked layers may run: the larger of
// the requested timeouts (each layer runs concurrently), never below the
// server's WriteTimeout so the extension only ever grants more time.
func searchWriteBudget(req SearchRequestBody) time.Duration {
	ms := 0
	if req.Swarm && req.SwarmTimeout > ms {
		ms = req.SwarmTimeout
	}
	if req.DHT && req.DHTTimeout > ms {
		ms = req.DHTTimeout
	}
	if ms > maxSearchWriteMS {
		ms = maxSearchWriteMS
	}
	return time.Duration(ms) * time.Millisecond
}

func (s *Server) searchRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /search", s.handleSearch)
	mux.HandleFunc("GET /index/stats", s.handleIndexStats)
	mux.HandleFunc("GET /index/unmarked", s.handleUnmarked)
	mux.HandleFunc("POST /index/privacy", s.handleSetPrivacy)
}

// handleSearch runs Layer L (and, later, S/D). A nil Search collaborator is
// NOT a 503: it answers 200 with an empty local block — Layer L is simply
// off. A Layer-L error IS fatal (500); swarm/DHT errors surface inline
// (later slices).
func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	var req SearchRequestBody
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.Q == "" {
		http.Error(w, "missing query field 'q'", http.StatusBadRequest)
		return
	}
	if len(req.Q) > maxSearchQueryBytes {
		http.Error(w, fmt.Sprintf("query too long: %d bytes (max %d)", len(req.Q), maxSearchQueryBytes), http.StatusBadRequest)
		return
	}
	limit := req.Limit
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}

	// A swarm/DHT search may legitimately run for its requested budget, which
	// can exceed the server-wide WriteTimeout; without this the connection is
	// cut and the client gets EOF instead of the JSON with the inline error.
	if req.Swarm || req.DHT {
		// Never below the server default: a request that omits the timeouts
		// runs the daemon's defaults (DHT 5 s + grace), which a deadline of
		// budget+margin alone would cut short.
		d := searchWriteBudget(req) + searchWriteMargin
		if d < serverWriteTimeout {
			d = serverWriteTimeout
		}
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(d))
	}

	out := SearchResponse{Local: LocalBlock{Hits: []LocalHit{}}}
	if s.opts.Search != nil {
		res := s.opts.Search(SearchParams{
			Query:          req.Q,
			Limit:          limit,
			SignedBy:       req.SignedBy,
			Highlight:      req.Highlight,
			Swarm:          req.Swarm,
			SwarmTimeoutMS: req.SwarmTimeout,
			DHT:            req.DHT,
			DHTTimeoutMS:   req.DHTTimeout,
		})
		if res.LocalErr != nil {
			if res.LocalBadRequest {
				// The query itself is malformed — the caller's fault, not a
				// server fault. 400, not 500.
				http.Error(w, "bad query: "+res.LocalErr.Error(), http.StatusBadRequest)
				return
			}
			s.log.Warn("httpapi.local_err", "err", res.LocalErr)
			http.Error(w, "local search failed: "+res.LocalErr.Error(), http.StatusInternalServerError)
			return
		}
		out.Local = res.Local
		if out.Local.Hits == nil {
			out.Local.Hits = []LocalHit{}
		}
		// Layer-S AND Layer-D failures are surfaced inline (a 200 with the
		// block's error string), never a 5xx (§5.9). Each block appears only
		// when the adapter produced one.
		out.Swarm = res.Swarm
		out.Dht = res.Dht
	}
	writeJSON(w, out)
}

func (s *Server) handleIndexStats(w http.ResponseWriter, _ *http.Request) {
	if s.opts.IndexStats == nil {
		http.Error(w, "index not configured", http.StatusServiceUnavailable)
		return
	}
	stats, err := s.opts.IndexStats()
	if err != nil {
		http.Error(w, "stats: "+err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, stats)
}

// SetIndexPrivacy errors.
var (
	ErrNotIndexed     = errors.New("torrent is not in the index")
	ErrPrivateTorrent = errors.New("torrent is private and cannot be marked public")
)

func (s *Server) handleUnmarked(w http.ResponseWriter, _ *http.Request) {
	if s.opts.UnmarkedTorrents == nil {
		http.Error(w, "index not configured", http.StatusServiceUnavailable)
		return
	}
	list, err := s.opts.UnmarkedTorrents()
	if err != nil {
		http.Error(w, "unmarked: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if list == nil {
		list = []UnmarkedTorrent{}
	}
	writeJSON(w, UnmarkedResponse{Torrents: list})
}

func (s *Server) handleSetPrivacy(w http.ResponseWriter, r *http.Request) {
	if s.opts.SetIndexPrivacy == nil {
		http.Error(w, "index not configured", http.StatusServiceUnavailable)
		return
	}
	var req PrivacyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	ih := strings.ToLower(strings.TrimSpace(req.InfoHash))
	if b, err := hex.DecodeString(ih); err != nil || len(b) != 20 {
		http.Error(w, ErrBadInfohash.Error(), http.StatusBadRequest)
		return
	}
	if req.Private == nil { // publishing by omission would be the wrong default
		http.Error(w, "private must be true or false", http.StatusBadRequest)
		return
	}
	switch err := s.opts.SetIndexPrivacy(ih, *req.Private); {
	case errors.Is(err, ErrNotIndexed):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, ErrPrivateTorrent):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		http.Error(w, "privacy: "+err.Error(), http.StatusInternalServerError)
	default:
		writeJSON(w, map[string]any{"ok": true, "infohash": ih, "private": *req.Private})
	}
}
