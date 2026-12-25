package engine

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/anacrolix/torrent"

	"github.com/swartznet/swartznet/internal/config"
)

// TestReservedPortBlock runs against real reserved ports. scripts/ci-reserved-ports.sh
// makes Windows hand out TCP ports only from a block that is reserved for UDP, then
// sets SWARTZNET_RESERVED_PORTS. It changes system settings, so it is for CI.
func TestReservedPortBlock(t *testing.T) {
	if os.Getenv("SWARTZNET_RESERVED_PORTS") == "" {
		t.Skip("needs scripts/ci-reserved-ports.sh")
	}
	tc := torrent.NewDefaultClientConfig()
	tc.DataDir, tc.ListenPort = t.TempDir(), 0
	tc.NoDHT, tc.NoDefaultPortForwarding, tc.DisableIPv6 = true, true, true
	tc.ListenHost = func(string) string { return "127.0.0.1" }
	cl, err := torrent.NewClient(tc)
	if err == nil {
		cl.Close()
		t.Fatalf("the library got port %d: the block is not reserved, so this proves nothing", cl.LocalPort())
	}
	if !strings.Contains(err.Error(), "subsequent listen") {
		t.Fatalf("the library failed in another way: %v", err)
	}
	t.Logf("library alone: %v", err)

	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.ListenHost, cfg.ListenPort = "127.0.0.1", 0
	cfg.DisableDHT, cfg.DisablePortForwarding, cfg.DisableIPv6 = true, true, true
	e, err := New(context.Background(), cfg, slog.Default())
	if err != nil {
		t.Fatalf("engine did not start: %v", err)
	}
	defer e.Close()
	if p := e.client.LocalPort(); p < retryPortMin || p > retryPortMax {
		t.Fatalf("listening on %d, want %d-%d", p, retryPortMin, retryPortMax)
	}
}
