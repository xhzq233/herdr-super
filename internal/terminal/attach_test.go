//go:build linux || darwin

package terminal

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

func TestAttachPreservesResizeDuringInitialHandshake(t *testing.T) {
	master, name, err := openPTY()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { master.Close() })
	slave, err := os.OpenFile(name, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { slave.Close() })
	initial := terminalSize{Rows: 24, Cols: 80}
	want := terminalSize{Rows: 60, Cols: 59}
	if err := setTerminalSize(master, initial); err != nil {
		t.Fatal(err)
	}
	output, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	viewer, relay := net.Pipe()
	t.Cleanup(func() { viewer.Close(); relay.Close() })
	finished := make(chan error, 1)
	go func() { finished <- relayAttach(relay, slave, output) }()
	_ = viewer.SetReadDeadline(time.Now().Add(3 * time.Second))
	// Stop the initial frame between header and payload. ttyd resizes the
	// PTY at this exact point; the relay must already hold the SIGWINCH hook.
	var header [5]byte
	if _, err := io.ReadFull(viewer, header[:]); err != nil {
		t.Fatal(err)
	}
	if err := setTerminalSize(master, want); err != nil {
		t.Fatal(err)
	}
	observed := make(chan os.Signal, 1)
	signal.Notify(observed, syscall.SIGWINCH)
	defer signal.Stop(observed)
	if err := syscall.Kill(os.Getpid(), syscall.SIGWINCH); err != nil {
		t.Fatal(err)
	}
	select {
	case <-observed:
	case <-time.After(3 * time.Second):
		t.Fatal("resize signal was not delivered")
	}
	payload := make([]byte, binary.BigEndian.Uint32(header[1:]))
	if _, err := io.ReadFull(viewer, payload); err != nil {
		t.Fatal(err)
	}
	if got, _ := decodeResize(payload); got != initial {
		t.Fatalf("initial size = %+v", got)
	}
	kind, payload, err := readAttachFrame(bufio.NewReader(viewer))
	if err != nil {
		t.Fatalf("startup resize was lost: %v", err)
	}
	if got, ok := decodeResize(payload); kind != attachFrameResize || !ok || got != want {
		t.Fatalf("resize = %d %+v, want %+v", kind, got, want)
	}
	_ = viewer.Close()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not stop")
	}
}
