//go:build linux || darwin

package terminal

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Herdr keeps per-client UI state, such as which agent completions have been
// viewed, inside its TUI client process. ttyd starts a process per WebSocket,
// so a fresh Herdr client per reconnect would lose that state. The holder
// keeps one Herdr client alive on a server-owned PTY; each ttyd connection
// runs a small relay (__herdr_attach) that streams into it.

const (
	attachFrameData   byte = 0
	attachFrameResize byte = 1
	attachMaxFrame         = 1 << 20

	holderClientQueue = 512
	// Herdr repaints on SIGWINCH. The kernel only signals real size changes,
	// so a new viewer gets a one-row bump and then the real size back.
	holderRepaintDelay = 60 * time.Millisecond
)

type clientHolder struct {
	command     []string
	dir         string
	environment []string
	stderr      io.Writer

	mu      sync.Mutex
	writeMu sync.Mutex
	master  *os.File
	process *os.Process
	size    terminalSize
	modes   *terminalModes
	viewers map[*holderViewer]struct{}
	closed  bool
}

type holderViewer struct {
	conn   net.Conn
	output chan []byte
	size   terminalSize
	once   sync.Once
}

func (viewer *holderViewer) close() {
	viewer.once.Do(func() {
		close(viewer.output)
		_ = viewer.conn.Close()
	})
}

func newClientHolder(command []string, dir string, environment []string, stderr io.Writer) *clientHolder {
	if stderr == nil {
		stderr = io.Discard
	}
	return &clientHolder{
		command:     command,
		dir:         dir,
		environment: environment,
		stderr:      stderr,
		viewers:     map[*holderViewer]struct{}{},
	}
}

// startClientHolder keeps one Herdr client alive across browser reconnects and
// returns the ttyd command that attaches to it.
func startClientHolder(cfg Config, stderr io.Writer) ([]string, func(), error) {
	if stderr == nil {
		stderr = io.Discard
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, nil, fmt.Errorf("find server executable: %w", err)
	}
	dir, err := os.MkdirTemp("", "herdr-tty-")
	if err != nil {
		return nil, nil, fmt.Errorf("create holder socket directory: %w", err)
	}
	socketPath := filepath.Join(dir, "client.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, nil, fmt.Errorf("listen on holder socket: %w", err)
	}
	// Herdr 0.9 uses this remote-terminal marker to send OSC 52 to the
	// browser instead of writing to the server's local clipboard.
	environment := append(ChildEnvironment(os.Environ()), "TERM=xterm-256color", "SSH_TTY=/dev/tty")
	holder := newClientHolder(cfg.HerdrCommand(), cfg.CWD, environment, stderr)
	go func() {
		if err := holder.Serve(listener); err != nil {
			fmt.Fprintf(stderr, "holder socket: %v\n", err)
		}
	}()
	return []string{executable, AttachClientCommand, socketPath}, func() {
		_ = listener.Close()
		holder.Close()
		_ = os.RemoveAll(dir)
	}, nil
}

// Serve accepts attach relays until the listener closes.
func (holder *clientHolder) Serve(listener net.Listener) error {
	for {
		conn, err := listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go holder.handle(conn)
	}
}

func (holder *clientHolder) handle(conn net.Conn) {
	reader := bufio.NewReader(conn)
	kind, payload, err := readAttachFrame(reader)
	if err != nil || kind != attachFrameResize {
		_ = conn.Close()
		return
	}
	size, ok := decodeResize(payload)
	if !ok {
		_ = conn.Close()
		return
	}
	viewer, err := holder.attach(conn, size)
	if err != nil {
		fmt.Fprintf(holder.stderr, "attach Herdr client: %v\n", err)
		_ = conn.Close()
		return
	}
	go func() {
		for chunk := range viewer.output {
			if _, err := conn.Write(chunk); err != nil {
				holder.detach(viewer)
				for range viewer.output {
				}
				return
			}
		}
	}()
	defer holder.detach(viewer)
	for {
		kind, payload, err := readAttachFrame(reader)
		if err != nil {
			return
		}
		switch kind {
		case attachFrameData:
			holder.write(payload)
		case attachFrameResize:
			if size, ok := decodeResize(payload); ok {
				holder.resize(viewer, size)
			}
		}
	}
}

func (holder *clientHolder) attach(conn net.Conn, size terminalSize) (*holderViewer, error) {
	holder.mu.Lock()
	defer holder.mu.Unlock()
	if holder.closed {
		return nil, errors.New("holder is closed")
	}
	viewer := &holderViewer{conn: conn, output: make(chan []byte, holderClientQueue), size: size}
	if holder.master == nil {
		// Start lazily so Herdr's startup terminal queries reach a browser.
		if err := holder.start(size); err != nil {
			return nil, err
		}
		holder.viewers[viewer] = struct{}{}
		return viewer, nil
	}
	if replay := holder.modes.replay(); len(replay) > 0 {
		viewer.output <- replay
	}
	holder.viewers[viewer] = struct{}{}
	target := holder.sharedSize()
	if target == holder.size && target.Rows > 1 {
		bump := target
		bump.Rows--
		holder.setSize(bump)
		master := holder.master
		time.AfterFunc(holderRepaintDelay, func() {
			holder.mu.Lock()
			defer holder.mu.Unlock()
			if holder.master == master && holder.size == bump && holder.sharedSize() == target {
				holder.setSize(target)
			}
		})
	} else {
		holder.setSize(target)
	}
	return viewer, nil
}

func (holder *clientHolder) start(size terminalSize) error {
	master, slaveName, err := openPTY()
	if err != nil {
		return fmt.Errorf("open pty: %w", err)
	}
	slave, err := os.OpenFile(slaveName, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		master.Close()
		return fmt.Errorf("open pty slave: %w", err)
	}
	defer slave.Close()
	if err := setTerminalSize(master, size); err != nil {
		master.Close()
		return fmt.Errorf("size pty: %w", err)
	}
	command := exec.Command(holder.command[0], holder.command[1:]...)
	command.Dir = holder.dir
	command.Env = holder.environment
	command.Stdin, command.Stdout, command.Stderr = slave, slave, slave
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := command.Start(); err != nil {
		master.Close()
		return fmt.Errorf("start Herdr client: %w", err)
	}
	holder.master = master
	holder.process = command.Process
	holder.size = size
	holder.modes = newTerminalModes()
	go holder.pump(master, command)
	return nil
}

func (holder *clientHolder) pump(master *os.File, command *exec.Cmd) {
	buffer := make([]byte, 64*1024)
	for {
		count, err := master.Read(buffer)
		if count > 0 {
			chunk := append([]byte(nil), buffer[:count]...)
			holder.mu.Lock()
			holder.modes.feed(chunk)
			for viewer := range holder.viewers {
				select {
				case viewer.output <- chunk:
				default:
					// A stalled browser must not block Herdr's output.
					delete(holder.viewers, viewer)
					viewer.close()
				}
			}
			holder.mu.Unlock()
		}
		if err != nil {
			break
		}
	}
	_ = command.Process.Kill()
	_ = command.Wait()
	holder.mu.Lock()
	defer holder.mu.Unlock()
	if holder.master == master {
		holder.master = nil
		holder.process = nil
		_ = master.Close()
		// Herdr exited; the browsers see a closed connection and the next
		// attach starts a new client.
		for viewer := range holder.viewers {
			delete(holder.viewers, viewer)
			viewer.close()
		}
	}
}

func (holder *clientHolder) setSize(size terminalSize) {
	if holder.master == nil || size.Rows == 0 || size.Cols == 0 {
		return
	}
	if err := setTerminalSize(holder.master, size); err == nil {
		holder.size = size
	}
}

// Every viewer receives the same stream, so its grid must fit the smallest
// connected viewport. A wider browser must not crop a phone/PWA's right edge.
// Called with holder.mu held.
func (holder *clientHolder) sharedSize() terminalSize {
	var size terminalSize
	for viewer := range holder.viewers {
		if size.Cols == 0 || viewer.size.Cols < size.Cols {
			size.Cols = viewer.size.Cols
		}
		if size.Rows == 0 || viewer.size.Rows < size.Rows {
			size.Rows = viewer.size.Rows
		}
	}
	return size
}

func (holder *clientHolder) resize(viewer *holderViewer, size terminalSize) {
	holder.mu.Lock()
	defer holder.mu.Unlock()
	if _, connected := holder.viewers[viewer]; !connected {
		return
	}
	viewer.size = size
	if target := holder.sharedSize(); target != holder.size {
		holder.setSize(target)
	}
}

func (holder *clientHolder) write(data []byte) {
	holder.mu.Lock()
	master := holder.master
	holder.mu.Unlock()
	if master == nil {
		return
	}
	holder.writeMu.Lock()
	defer holder.writeMu.Unlock()
	_, _ = master.Write(data)
}

func (holder *clientHolder) detach(viewer *holderViewer) {
	holder.mu.Lock()
	if _, connected := holder.viewers[viewer]; connected {
		delete(holder.viewers, viewer)
		if target := holder.sharedSize(); target.Cols > 0 && target != holder.size {
			holder.setSize(target)
		}
	}
	holder.mu.Unlock()
	viewer.close()
}

// Close stops the Herdr client. Herdr can hang in its SIGHUP path, so it is
// killed rather than left to notice the closed PTY.
func (holder *clientHolder) Close() {
	holder.mu.Lock()
	defer holder.mu.Unlock()
	holder.closed = true
	if holder.process != nil {
		_ = holder.process.Kill()
	}
	for viewer := range holder.viewers {
		delete(holder.viewers, viewer)
		viewer.close()
	}
}

func readAttachFrame(reader *bufio.Reader) (byte, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return 0, nil, err
	}
	length := binary.BigEndian.Uint32(header[1:])
	if length > attachMaxFrame {
		return 0, nil, errors.New("attach frame too large")
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(reader, payload); err != nil {
		return 0, nil, err
	}
	return header[0], payload, nil
}

func writeAttachFrame(writer io.Writer, kind byte, payload []byte) error {
	frame := make([]byte, 5+len(payload))
	frame[0] = kind
	binary.BigEndian.PutUint32(frame[1:], uint32(len(payload)))
	copy(frame[5:], payload)
	_, err := writer.Write(frame)
	return err
}

func encodeResize(size terminalSize) []byte {
	payload := make([]byte, 4)
	binary.BigEndian.PutUint16(payload[0:], size.Cols)
	binary.BigEndian.PutUint16(payload[2:], size.Rows)
	return payload
}

func decodeResize(payload []byte) (terminalSize, bool) {
	if len(payload) != 4 {
		return terminalSize{}, false
	}
	size := terminalSize{Cols: binary.BigEndian.Uint16(payload[0:]), Rows: binary.BigEndian.Uint16(payload[2:])}
	return size, size.Cols > 0 && size.Rows > 0
}

// terminalModes tracks the terminal state Herdr set up at startup (alternate
// screen, mouse and focus reporting, bracketed paste, keyboard protocol, title)
// so a newly attached browser terminal can be put in the same state before
// Herdr repaints it.
type terminalModes struct {
	private map[int]bool
	kitty   []int
	title   string

	state int
	seq   []byte
}

const (
	modeGround = iota
	modeEscape
	modeCSI
	modeOSC
	modeOSCEscape
	modeString
	modeStringEscape
	maxSequence = 4096
)

func newTerminalModes() *terminalModes {
	return &terminalModes{private: map[int]bool{}}
}

func (modes *terminalModes) feed(data []byte) {
	for i := 0; i < len(data); i++ {
		switch modes.state {
		case modeGround:
			idx := bytes.IndexByte(data[i:], 0x1b)
			if idx < 0 {
				return
			}
			i += idx
			modes.state = modeEscape
		case modeEscape:
			switch data[i] {
			case '[':
				modes.state, modes.seq = modeCSI, modes.seq[:0]
			case ']':
				modes.state, modes.seq = modeOSC, modes.seq[:0]
			case 'P', '_', '^', 'X':
				modes.state = modeString
			case 0x1b:
			default:
				modes.state = modeGround
			}
		case modeCSI:
			value := data[i]
			if value >= 0x40 && value <= 0x7e {
				modes.csi(modes.seq, value)
				modes.state = modeGround
			} else if value == 0x1b {
				modes.state = modeEscape
			} else if len(modes.seq) < maxSequence {
				modes.seq = append(modes.seq, value)
			}
		case modeOSC:
			value := data[i]
			switch value {
			case 0x07:
				modes.osc(modes.seq)
				modes.state = modeGround
			case 0x1b:
				modes.state = modeOSCEscape
			default:
				if len(modes.seq) < maxSequence {
					modes.seq = append(modes.seq, value)
				}
			}
		case modeOSCEscape:
			if data[i] == '\\' {
				modes.osc(modes.seq)
				modes.state = modeGround
			} else {
				modes.state = modeEscape
				i--
			}
		case modeString:
			idx := bytes.IndexByte(data[i:], 0x1b)
			if idx < 0 {
				return
			}
			i += idx
			modes.state = modeStringEscape
		case modeStringEscape:
			if data[i] == '\\' {
				modes.state = modeGround
			} else if data[i] != 0x1b {
				modes.state = modeString
			}
		}
	}
}

func parseUintBytes(raw []byte) (int, bool) {
	if len(raw) == 0 || len(raw) > 9 {
		return 0, false
	}
	value := 0
	for _, b := range raw {
		if b < '0' || b > '9' {
			return 0, false
		}
		value = value*10 + int(b-'0')
	}
	return value, true
}

func (modes *terminalModes) csi(sequence []byte, final byte) {
	if len(sequence) == 0 {
		return
	}
	prefix := sequence[0]
	body := sequence[1:]
	switch {
	case prefix == '?' && (final == 'h' || final == 'l'):
		enabled := final == 'h'
		for len(body) > 0 {
			field := body
			if sep := bytes.IndexByte(body, ';'); sep >= 0 {
				field = body[:sep]
				body = body[sep+1:]
			} else {
				body = nil
			}
			// Synchronized output (2026) only brackets frames in flight.
			if mode, ok := parseUintBytes(field); ok && mode != 2026 {
				modes.private[mode] = enabled
			}
		}
	case prefix == '>' && final == 'u':
		flags, _ := parseUintBytes(body)
		modes.kitty = append(modes.kitty, flags)
	case prefix == '<' && final == 'u':
		count := 1
		if len(body) > 0 {
			count, _ = parseUintBytes(body)
		}
		if count >= len(modes.kitty) {
			modes.kitty = modes.kitty[:0]
		} else if count > 0 {
			modes.kitty = modes.kitty[:len(modes.kitty)-count]
		}
	case prefix == '=' && final == 'u':
		field := body
		if sep := bytes.IndexByte(body, ';'); sep >= 0 {
			field = body[:sep]
		}
		flags, _ := parseUintBytes(field)
		if len(modes.kitty) == 0 {
			modes.kitty = append(modes.kitty, flags)
		} else {
			modes.kitty[len(modes.kitty)-1] = flags
		}
	}
}

func (modes *terminalModes) osc(sequence []byte) {
	if len(sequence) >= 2 && (sequence[0] == '0' || sequence[0] == '2') && sequence[1] == ';' {
		modes.title = string(sequence[2:])
	}
}

func (modes *terminalModes) replay() []byte {
	var out strings.Builder
	if modes.private[1049] {
		out.WriteString("\x1b[?1049h")
	}
	numbers := make([]int, 0, len(modes.private))
	for mode := range modes.private {
		if mode != 1049 {
			numbers = append(numbers, mode)
		}
	}
	sort.Ints(numbers)
	for _, mode := range numbers {
		suffix := "l"
		if modes.private[mode] {
			suffix = "h"
		}
		fmt.Fprintf(&out, "\x1b[?%d%s", mode, suffix)
	}
	for _, flags := range modes.kitty {
		fmt.Fprintf(&out, "\x1b[>%du", flags)
	}
	if modes.title != "" {
		fmt.Fprintf(&out, "\x1b]2;%s\x07", modes.title)
	}
	return []byte(out.String())
}
