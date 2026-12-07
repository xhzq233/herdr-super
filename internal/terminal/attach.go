//go:build linux || darwin

package terminal

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// AttachClientCommand is the hidden subcommand ttyd runs per browser
// connection to relay into the persistent Herdr client holder.
const AttachClientCommand = "__herdr_attach"

// RunAttach relays a ttyd terminal to the holder socket until either side ends.
func RunAttach(socketPath string, stdin, stdout *os.File) error {
	conn, err := net.Dial("unix", socketPath)
	if err != nil {
		return fmt.Errorf("connect to Herdr client holder: %w", err)
	}
	defer conn.Close()
	return relayAttach(conn, stdin, stdout)
}

func relayAttach(conn net.Conn, stdin, stdout *os.File) error {
	// ttyd can set the PTY size while the relay is starting. Subscribe before
	// reading/sending the first size so that change cannot fall into the gap
	// between the initial snapshot and installing the SIGWINCH handler.
	resized := make(chan os.Signal, 1)
	signal.Notify(resized, syscall.SIGWINCH)
	defer signal.Stop(resized)
	if state, err := makeRaw(stdin); err == nil {
		defer restoreTerminal(stdin, state)
	}

	var writeMu sync.Mutex
	send := func(kind byte, payload []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return writeAttachFrame(conn, kind, payload)
	}
	sendSize := func() error {
		size, err := getTerminalSize(stdin)
		if err != nil || size.Rows == 0 || size.Cols == 0 {
			size = terminalSize{Rows: 24, Cols: 80}
		}
		return send(attachFrameResize, encodeResize(size))
	}
	if err := sendSize(); err != nil {
		return err
	}
	stopped := make(chan struct{})
	defer close(stopped)
	go func() {
		for {
			select {
			case <-stopped:
				return
			case <-resized:
				if sendSize() != nil {
					return
				}
			}
		}
	}()

	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(stdout, conn)
		done <- struct{}{}
	}()
	go func() {
		buffer := make([]byte, 32*1024)
		for {
			count, err := stdin.Read(buffer)
			if count > 0 && send(attachFrameData, buffer[:count]) != nil {
				break
			}
			if err != nil {
				break
			}
		}
		done <- struct{}{}
	}()
	<-done
	return nil
}
