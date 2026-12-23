package engine

import (
	"errors"
	"testing"

	"github.com/anacrolix/torrent"
)

func TestNewClientRetriesAutomaticPort(t *testing.T) {
	refused := errors.New("subsequent listen: listen udp4 :65291: bind: forbidden by its access permissions")
	for name, tc := range map[string]struct {
		port, failures int
		err            error
		calls          int
		ok             bool
	}{
		"second port works":  {0, 2, refused, 3, true},
		"gives up":           {0, listenTries + 5, refused, listenTries, false},
		"chosen port":        {42069, 1, refused, 1, false},
		"some other failure": {0, 1, errors.New("first listen: no"), 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := torrent.NewDefaultClientConfig()
			cfg.ListenPort = tc.port
			calls := 0
			cl, err := newClient(cfg, func(*torrent.ClientConfig) (*torrent.Client, error) {
				if calls++; calls <= tc.failures {
					return nil, tc.err
				}
				return &torrent.Client{}, nil
			})
			if calls != tc.calls || (err == nil) != tc.ok || (cl != nil) != tc.ok {
				t.Fatalf("calls = %d, err = %v; want %d calls, ok = %v", calls, err, tc.calls, tc.ok)
			}
		})
	}
}
