//go:build linux || darwin

package terminal

import (
	"bufio"
	"bytes"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestTerminalModesReplayHerdrStartupState(t *testing.T) {
	modes := newTerminalModes()
	startup := "\x1b[?1000l\x1b[?1049h\x1b[?1000h\x1b[?1002h\x1b[?1006h\x1b[?2004h" +
		"\x1b[?1004h\x1b[>7u\x1b[?7l\x1b]10;?\x1b\\\x1b[?2026h\x1b[?25l\x1b]0;host: repo\x07\x1b[?2026l"
	// Feed byte by byte: PTY reads can split escape sequences anywhere.
	for i := 0; i < len(startup); i++ {
		modes.feed([]byte{startup[i]})
	}
	got := string(modes.replay())
	want := "\x1b[?1049h\x1b[?7l\x1b[?25l\x1b[?1000h\x1b[?1002h\x1b[?1004h\x1b[?1006h\x1b[?2004h" +
		"\x1b[>7u\x1b]2;host: repo\x07"
	if got != want {
		t.Fatalf("replay = %q, want %q", got, want)
	}

	modes.feed([]byte("\x1b[<u\x1b[?1049l"))
	if got := string(modes.replay()); strings.Contains(got, "1049h") || strings.Contains(got, ">7u") {
		t.Fatalf("replay after reset = %q", got)
	}
}

func TestTerminalModesFeedHotPathZeroAllocs(t *testing.T) {
	modes := newTerminalModes()
	// Warm up seq slice and private map capacity before measuring.
	modes.feed([]byte("\x1b[?1049h\x1b[?2026h\x1b[38;2;138;180;248mhello\x1b[0m\x1b[?2026l"))
	frame := []byte(strings.Repeat("\x1b[12;40H\x1b[38;2;200;210;220m│ streaming output line │\x1b[0m\x1b[K", 32) +
		"\x1b]52;c;aGVsbG8=\x07\x1b[?2026h\x1b[?2026l")
	allocs := testing.AllocsPerRun(50, func() {
		modes.feed(frame)
	})
	if allocs != 0 {
		t.Fatalf("hot-path modes.feed allocated %.1f times/run, want 0", allocs)
	}
}

type attachTestClient struct {
	conn   net.Conn
	output chan string
}

func dialHolder(t *testing.T, socket string, size terminalSize) *attachTestClient {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := writeAttachFrame(conn, attachFrameResize, encodeResize(size)); err != nil {
		t.Fatal(err)
	}
	client := &attachTestClient{conn: conn, output: make(chan string, 64)}
	go func() {
		reader := bufio.NewReader(conn)
		buffer := make([]byte, 4096)
		for {
			count, err := reader.Read(buffer)
			if count > 0 {
				client.output <- string(buffer[:count])
			}
			if err != nil {
				close(client.output)
				return
			}
		}
	}()
	return client
}

func (client *attachTestClient) waitFor(t *testing.T, needle string) string {
	t.Helper()
	var seen strings.Builder
	deadline := time.After(5 * time.Second)
	for !strings.Contains(seen.String(), needle) {
		select {
		case chunk, ok := <-client.output:
			if !ok {
				t.Fatalf("connection closed waiting for %q; got %q", needle, seen.String())
			}
			seen.WriteString(chunk)
		case <-deadline:
			t.Fatalf("timed out waiting for %q; got %q", needle, seen.String())
		}
	}
	return seen.String()
}

func TestHolderHelperProcess(t *testing.T) {
	if os.Getenv("HERDR_TTY_HOLDER_HELPER") != "1" {
		t.Skip("helper process")
	}
	_, _ = makeRaw(os.Stdin)
	fmt.Printf("\x1b[?1049h\x1b[?2004hstarted %d\r\n", os.Getpid())
	resized := make(chan os.Signal, 1)
	signal.Notify(resized, syscall.SIGWINCH)
	go func() {
		for range resized {
			size, _ := getTerminalSize(os.Stdin)
			fmt.Printf("size %d %d\r\n", size.Rows, size.Cols)
		}
	}()
	buffer := make([]byte, 1)
	for {
		if _, err := os.Stdin.Read(buffer); err != nil {
			os.Exit(0)
		}
		fmt.Printf("got %s\r\n", buffer)
	}
}

func TestClientHolderKeepsOneClientAcrossReconnects(t *testing.T) {
	// Darwin's Unix socket pathname limit is shorter than testing.T.TempDir's
	// generated path under the default /var/folders temporary directory.
	dir, err := os.MkdirTemp("", "holder-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "client.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	// A stand-in TUI (this test binary): sets modes once, reports every
	// resize and echoes input.
	environment := append(os.Environ(), "HERDR_TTY_HOLDER_HELPER=1")
	holder := newClientHolder([]string{os.Args[0], "-test.run=^TestHolderHelperProcess$"}, dir, environment, &bytes.Buffer{})
	go func() { _ = holder.Serve(listener) }()
	t.Cleanup(func() { _ = listener.Close(); holder.Close() })

	first := dialHolder(t, socket, terminalSize{Rows: 30, Cols: 100})
	started := first.waitFor(t, "\r\n")
	if !strings.Contains(started, "started ") {
		t.Fatalf("first output = %q", started)
	}
	if err := writeAttachFrame(first.conn, attachFrameData, []byte("x")); err != nil {
		t.Fatal(err)
	}
	first.waitFor(t, "got x")
	_ = first.conn.Close()

	second := dialHolder(t, socket, terminalSize{Rows: 30, Cols: 100})
	output := second.waitFor(t, "size 30 100")
	if !strings.HasPrefix(output, "\x1b[?1049h\x1b[?2004h") {
		t.Fatalf("reattach did not replay modes first: %q", output)
	}
	if strings.Contains(output, "started ") {
		t.Fatalf("reattach started a new client: %q", output)
	}
	if err := writeAttachFrame(second.conn, attachFrameResize, encodeResize(terminalSize{Rows: 20, Cols: 70})); err != nil {
		t.Fatal(err)
	}
	second.waitFor(t, "size 20 70")
}

func TestSharedClientSizeNeverExceedsNarrowViewer(t *testing.T) {
	master, name, err := openPTY()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	slave, err := os.OpenFile(name, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()
	holder := newClientHolder(nil, "", nil, &bytes.Buffer{})
	holder.master = master
	holder.modes = newTerminalModes()
	wide, widePeer := net.Pipe()
	defer widePeer.Close()
	defer wide.Close()
	large, err := holder.attach(wide, terminalSize{Rows: 60, Cols: 180})
	if err != nil {
		t.Fatal(err)
	}
	narrow, narrowPeer := net.Pipe()
	defer narrowPeer.Close()
	defer narrow.Close()
	small, err := holder.attach(narrow, terminalSize{Rows: 40, Cols: 59})
	if err != nil {
		t.Fatal(err)
	}
	assertSize := func(want terminalSize) {
		t.Helper()
		got, err := getTerminalSize(master)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("PTY size = %+v, want %+v", got, want)
		}
	}
	assertSize(terminalSize{Rows: 40, Cols: 59})
	holder.resize(large, terminalSize{Rows: 70, Cols: 200})
	assertSize(terminalSize{Rows: 40, Cols: 59})
	holder.resize(small, terminalSize{Rows: 45, Cols: 80})
	assertSize(terminalSize{Rows: 45, Cols: 80})
	holder.detach(small)
	assertSize(terminalSize{Rows: 70, Cols: 200})
	// A signal already queued by a closed relay cannot resize the new viewer.
	holder.resize(small, terminalSize{Rows: 24, Cols: 80})
	assertSize(terminalSize{Rows: 70, Cols: 200})
	holder.detach(large)
}
