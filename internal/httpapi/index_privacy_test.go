package httpapi

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestIndexPrivacyEndpoints(t *testing.T) {
	ih := strings.Repeat("ab", 20)
	var got []bool
	addr := startSearchServer(t, Options{
		UnmarkedTorrents: func() ([]UnmarkedTorrent, error) { return []UnmarkedTorrent{{InfoHash: ih, Name: "old"}}, nil },
		SetIndexPrivacy: func(h string, private bool) error {
			switch h[0] {
			case 'c':
				return ErrNotIndexed
			case 'd':
				return ErrPrivateTorrent
			}
			got = append(got, private)
			return nil
		},
	})
	bare := startSearchServer(t, Options{})
	do := func(method, addr, path, body string) (int, string) {
		req, _ := http.NewRequest(method, "http://"+addr+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := do("GET", addr, "/index/unmarked", ""); code != 200 || !strings.Contains(body, ih) {
		t.Errorf("unmarked: %d %s", code, body)
	}
	for _, tc := range []struct {
		addr, body string
		want       int
	}{
		{addr, `{"infohash":"` + strings.ToUpper(ih) + `","private":false}`, 200},
		{addr, `{"infohash":"` + ih + `","private":true}`, 200},
		{addr, `{"infohash":"` + ih + `"}`, 400}, // never public by omission
		{addr, `{"infohash":"zz","private":true}`, 400},
		{addr, `{`, 400},
		{addr, `{"infohash":"` + strings.Repeat("cc", 20) + `","private":false}`, 404},
		{addr, `{"infohash":"` + strings.Repeat("dd", 20) + `","private":false}`, 409},
		{bare, `{"infohash":"` + ih + `","private":true}`, 503},
	} {
		if code, body := do("POST", tc.addr, "/index/privacy", tc.body); code != tc.want {
			t.Errorf("%s: %d %s, want %d", tc.body, code, body, tc.want)
		}
	}
	if len(got) != 2 || got[0] || !got[1] {
		t.Errorf("applied = %v", got)
	}
	if code, _ := do("GET", bare, "/index/unmarked", ""); code != 503 {
		t.Errorf("no index: %d", code)
	}
}
