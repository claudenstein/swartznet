package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Every response (UI, API, 404) must forbid framing: a hostile page could
// otherwise overlay this UI and steal a same-origin click.
func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	s := NewWithOptions("localhost:0", slog.New(slog.NewTextHandler(io.Discard, nil)), Options{})
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer s.Stop(context.Background())
	for _, path := range []string{"/", "/healthz", "/static/app.js", "/nope"} {
		resp, err := http.Get("http://" + s.Addr() + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got := resp.Header.Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("%s: X-Frame-Options = %q", path, got)
		}
		csp := resp.Header.Get("Content-Security-Policy")
		if !strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "default-src 'self'") {
			t.Errorf("%s: CSP = %q", path, csp)
		}
		if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: nosniff = %q", path, got)
		}
	}
}

// deadlineRecorder captures SetWriteDeadline, which http.ResponseController
// reaches through the optional method.
type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
	set      bool
}

func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	d.deadline, d.set = t, true
	return nil
}

func TestSearchExtendsWriteDeadlineForNetworkLayers(t *testing.T) {
	s := NewWithOptions("localhost:0", slog.New(slog.NewTextHandler(io.Discard, nil)), Options{})
	post := func(body string) *deadlineRecorder {
		rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		r := httptest.NewRequest("POST", "/search", strings.NewReader(body))
		s.handleSearch(rec, r)
		return rec
	}
	if rec := post(`{"q":"x"}`); rec.set {
		t.Error("local-only search must keep the server default deadline")
	}
	rec := post(`{"q":"x","swarm":true,"swarm_timeout_ms":30000}`)
	if !rec.set {
		t.Fatal("swarm search did not extend the write deadline")
	}
	// Must outlast the 30 s budget (the server WriteTimeout) plus a margin.
	if min := time.Now().Add(30*time.Second + searchWriteMargin - time.Second); rec.deadline.Before(min) {
		t.Errorf("deadline %v too early (want >= %v)", rec.deadline, min)
	}
	if !post(`{"q":"x","dht":true,"dht_timeout_ms":5000}`).set {
		t.Error("dht search did not extend the write deadline")
	}
	// A short or omitted timeout must never SHORTEN the server's 30 s deadline
	// (the daemon then runs its own defaults, DHT 5 s + grace).
	for _, body := range []string{`{"q":"x","dht":true}`, `{"q":"x","swarm":true,"swarm_timeout_ms":500}`} {
		rec := post(body)
		if min := time.Now().Add(serverWriteTimeout - time.Second); !rec.set || rec.deadline.Before(min) {
			t.Errorf("%s: deadline %v shorter than the server default", body, rec.deadline)
		}
	}
}

func TestSearchWriteBudget(t *testing.T) {
	for _, c := range []struct {
		req  SearchRequestBody
		want time.Duration
	}{
		{SearchRequestBody{Swarm: true, SwarmTimeout: 2000}, 2 * time.Second},
		{SearchRequestBody{Swarm: true, SwarmTimeout: 2000, DHT: true, DHTTimeout: 9000}, 9 * time.Second},
		{SearchRequestBody{DHT: true, DHTTimeout: 1 << 30}, 60 * time.Second},
		{SearchRequestBody{SwarmTimeout: 9000}, 0}, // layer not requested
	} {
		if got := searchWriteBudget(c.req); got != c.want {
			t.Errorf("%+v: %v, want %v", c.req, got, c.want)
		}
	}
}
