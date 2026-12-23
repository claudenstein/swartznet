package engine

import (
	"errors"
	"testing"

	"github.com/anacrolix/torrent"
)

func TestNewClientLeavesReservedPorts(t *testing.T) {
	refused := errors.New("subsequent listen: listen udp4 :63157: bind: forbidden by its access permissions")
	inUse := errors.New("first listen: listen tcp4 :20001: bind: address already in use")
	for name, tc := range map[string]struct {
		port  int
		errs  []error // one per call; then success
		calls int
		ok    bool
	}{
		"first port works":     {0, nil, 1, true},
		"reserved, then used":  {0, []error{refused, inUse, refused}, 4, true},
		"gives up":             {0, []error{refused, refused, refused, refused, refused, refused, refused, refused, refused, refused, refused}, listenTries, false},
		"chosen port":          {42069, []error{refused}, 1, false},
		"some other failure":   {0, []error{errors.New("no such storage")}, 1, false},
		"other failure, later": {0, []error{refused, errors.New("no such storage")}, 2, false},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := torrent.NewDefaultClientConfig()
			cfg.ListenPort = tc.port
			var ports []int
			cl, err := newClient(cfg, func(c *torrent.ClientConfig) (*torrent.Client, error) {
				ports = append(ports, c.ListenPort)
				if n := len(ports); n <= len(tc.errs) {
					return nil, tc.errs[n-1]
				}
				return &torrent.Client{}, nil
			})
			if len(ports) != tc.calls || (err == nil) != tc.ok || (cl != nil) != tc.ok {
				t.Fatalf("ports = %v, err = %v; want %d calls, ok = %v", ports, err, tc.calls, tc.ok)
			}
			if ports[0] != tc.port {
				t.Fatalf("first port = %d, want %d", ports[0], tc.port)
			}
			for _, p := range ports[1:] {
				if p < retryPortMin || p > retryPortMax {
					t.Fatalf("retried port %d is outside %d-%d", p, retryPortMin, retryPortMax)
				}
			}
		})
	}
}

// A retried port gives a working client.
func TestNewClientOnRetriedPort(t *testing.T) {
	cfg := torrent.NewDefaultClientConfig()
	cfg.DataDir, cfg.ListenPort, cfg.NoDHT, cfg.NoDefaultPortForwarding = t.TempDir(), 0, true, true
	first := true
	cl, err := newClient(cfg, func(c *torrent.ClientConfig) (*torrent.Client, error) {
		if first {
			first = false
			return nil, errors.New("subsequent listen: refused")
		}
		return torrent.NewClient(c)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	if p := cl.LocalPort(); p < retryPortMin || p > retryPortMax {
		t.Fatalf("listening on %d", p)
	}
}
