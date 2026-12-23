package engine

import (
	"strings"

	"github.com/anacrolix/torrent"
)

const listenTries = 10

// newClient starts the BitTorrent client. With port 0 the system picks a TCP port
// and the library then binds the same number on UDP and IPv6. Windows reserves port
// ranges per protocol, so that second bind can be refused; the library retries only
// when the port is in use. A failed client is closed whole, so another port can be
// tried. A port the user chose is never retried.
func newClient(tc *torrent.ClientConfig, create func(*torrent.ClientConfig) (*torrent.Client, error)) (*torrent.Client, error) {
	for try := 1; ; try++ {
		cl, err := create(tc)
		if err == nil || tc.ListenPort != 0 || try == listenTries || !strings.Contains(err.Error(), "subsequent listen") {
			return cl, err
		}
	}
}
