//go:build !windows

package main

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestCmdAddRealSignalPath drives cmdAdd itself — signalContext included — with
// real signals; the only automated guard on the exit-130 contract. It lives in
// a !windows file because syscall.Kill / syscall.SIGINT / syscall.SIGTERM do
// not exist on Windows (a runtime skip cannot keep the package's tests
// compiling there — the same discipline as internal/identity's umask test).
func TestCmdAddRealSignalPath(t *testing.T) {
	for _, tc := range []struct {
		name string
		sig  syscall.Signal
	}{
		{"SIGINT", syscall.SIGINT},
		{"SIGTERM", syscall.SIGTERM},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr := &syncBuffer{}, &syncBuffer{}
			codeCh := make(chan int, 1)
			args := append(addArgs(t, "--api-addr", "localhost:0"), dummyInfohash)
			go func() {
				codeCh <- cmdAdd(args, strings.NewReader(""), stdout, stderr)
			}()
			deadline := time.Now().Add(10 * time.Second)
			for !strings.Contains(stdout.String(), "HTTP API listening on ") {
				if time.Now().After(deadline) {
					t.Fatalf("add did not start; stderr=%q", stderr.String())
				}
				time.Sleep(5 * time.Millisecond)
			}
			// Twice, as timeout(1) does: the repeat must not kill the process.
			for range 2 {
				if err := syscall.Kill(os.Getpid(), tc.sig); err != nil {
					t.Fatal(err)
				}
				time.Sleep(20 * time.Millisecond)
			}
			select {
			case code := <-codeCh:
				if code != exitInterrupt {
					t.Fatalf("exit = %d, want %d", code, exitInterrupt)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("cmdAdd did not exit after %s", tc.name)
			}
		})
	}
}
