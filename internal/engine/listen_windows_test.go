package engine

import (
	"context"
	"log/slog"
	"math/bits"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"github.com/anacrolix/torrent"

	"github.com/swartznet/swartznet/internal/config"
)

const reservedBlock = 255 // the smallest automatic range Windows accepts

// TestReservedPortBlock runs against ports that Windows really refuses: it reserves a
// block for UDP, as Hyper-V, WSL and Docker do, and makes Windows hand out TCP ports
// only from it. That changes system settings, so it runs only in CI.
func TestReservedPortBlock(t *testing.T) {
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Getenv("SWARTZNET_RESERVED_PORTS") == "" {
		t.Skip("changes system port settings; CI only")
	}
	reserveUDPBlock(t)

	tc := torrent.NewDefaultClientConfig()
	tc.DataDir, tc.ListenPort = t.TempDir(), 0
	tc.NoDHT, tc.NoDefaultPortForwarding, tc.DisableIPv6 = true, true, true
	tc.ListenHost = func(string) string { return "127.0.0.1" }
	cl, err := torrent.NewClient(tc)
	if err == nil {
		port := cl.LocalPort()
		cl.Close()
		t.Fatalf("the library got port %d: the block is not reserved, so this proves nothing", port)
	}
	if !strings.Contains(err.Error(), "subsequent listen") {
		t.Fatalf("the library failed in another way: %v", err)
	}
	t.Logf("library alone: %v", err)

	// Not config.Default(): its other paths are the user's own files.
	cfg := config.Config{
		DataDir:    t.TempDir(),
		ListenHost: "127.0.0.1",
		DisableDHT: true, DisablePortForwarding: true, DisableIPv6: true,
	}
	e, err := New(context.Background(), cfg, slog.Default())
	if err != nil {
		t.Fatalf("engine did not start: %v", err)
	}
	defer e.Close()
	p := e.client.LocalPort()
	if p < retryPortMin || p > retryPortMax {
		t.Fatalf("listening on %d, want %d-%d", p, retryPortMin, retryPortMax)
	}
	t.Logf("engine: port %d", p)
}

func reserveUDPBlock(t *testing.T) {
	t.Helper()
	// "netsh ... add excludedportrange" is not enough: it only stops Windows from
	// handing the ports out, and a program may still ask for one.
	dll := syscall.NewLazyDLL("iphlpapi.dll")
	create := dll.NewProc("CreatePersistentUdpPortReservation")
	remove := dll.NewProc("DeletePersistentUdpPortReservation")
	netOrder := func(p int) uintptr { return uintptr(bits.ReverseBytes16(uint16(p))) }

	// Above the retry range. Windows refuses a block with a port in use.
	for start := 40000; start <= 45000; start += 1000 {
		var token uint64
		if rc, _, _ := create.Call(netOrder(start), reservedBlock, uintptr(unsafe.Pointer(&token))); rc != 0 {
			t.Logf("block %d: %v", start, syscall.Errno(rc))
			continue
		}
		t.Cleanup(func() { _, _, _ = remove.Call(netOrder(start), reservedBlock) })
		t.Cleanup(func() { _ = setDynamicTCP(49152, 16384) })
		if err := setDynamicTCP(start, reservedBlock); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatal("no block of ports could be reserved")
}

func setDynamicTCP(start, num int) error {
	return exec.Command("netsh", "int", "ipv4", "set", "dynamicport", "tcp",
		"start="+strconv.Itoa(start), "num="+strconv.Itoa(num)).Run()
}
