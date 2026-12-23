package engine

import (
	"math/rand/v2"
	"strings"

	"github.com/anacrolix/torrent"
)

const listenTries = 10

// Retried ports come from below the ranges Linux (32768 up) and Windows (49152 up)
// hand out by themselves.
const (
	retryPortMin = 20000
	retryPortMax = 32767
)

// newClient starts the BitTorrent client. With port 0 the system picks a TCP port
// and the library then binds the same number on UDP and IPv6. Windows reserves
// blocks of ports per protocol, so that second bind can be refused; the library
// retries only when the port is in use. Asking the system again does not help: it
// hands out neighbouring ports, inside the same block. So the next tries use a
// random port from elsewhere. A failed client is closed whole, which makes trying
// again safe. A port the user chose is never replaced.
func newClient(tc *torrent.ClientConfig, create func(*torrent.ClientConfig) (*torrent.Client, error)) (*torrent.Client, error) {
	cl, err := create(tc)
	if err == nil || tc.ListenPort != 0 || !strings.Contains(err.Error(), "subsequent listen") {
		return cl, err
	}
	for try := 1; try < listenTries && err != nil && strings.Contains(err.Error(), " listen: "); try++ {
		tc.ListenPort = retryPortMin + rand.IntN(retryPortMax-retryPortMin+1)
		cl, err = create(tc)
	}
	return cl, err
}
