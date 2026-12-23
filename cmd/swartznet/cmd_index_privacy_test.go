package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIndexPrivacyCommands(t *testing.T) {
	ih := strings.Repeat("ab", 20)
	var posted string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index/unmarked" {
			io.WriteString(w, `{"torrents":[{"infohash":"`+ih+`","name":"bad\u001b[31mname","size_bytes":2048}]}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		posted = r.URL.Path + " " + string(b)
		if strings.Contains(posted, "dddd") {
			http.Error(w, "torrent is private", http.StatusConflict)
			return
		}
		io.WriteString(w, `{"ok":true}`)
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	for _, tc := range []struct {
		args         []string
		code         int
		out, request string
	}{
		{[]string{"unmarked"}, exitOK, ih, ""},
		{[]string{"unmarked", "--json"}, exitOK, `"torrents"`, ""},
		{[]string{ih, "public"}, exitOK, "public", `"private":false`},
		{[]string{strings.ToUpper(ih), "private"}, exitOK, "private", ih + `","private":true`},
		{[]string{strings.Repeat("dd", 20), "public"}, exitRuntime, "", ""},
		{[]string{"zz", "public"}, exitUsage, "", ""},
		{[]string{"other"}, exitUsage, "", ""},
	} {
		posted = ""
		var so, se bytes.Buffer
		if code := cmdIndex(append([]string{"--api-addr", addr}, tc.args...), &so, &se); code != tc.code {
			t.Errorf("%v: exit %d (%s)", tc.args, code, se.String())
		}
		if !strings.Contains(so.String(), tc.out) || !strings.Contains(posted, tc.request) {
			t.Errorf("%v: out %q, request %q", tc.args, so.String(), posted)
		}
		if strings.Contains(so.String(), "\x1b") {
			t.Errorf("%v: raw escape from a torrent name reached the terminal", tc.args)
		}
	}
}
