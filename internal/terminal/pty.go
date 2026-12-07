//go:build linux || darwin

package terminal

import (
	"os"
	"syscall"
	"unsafe"
)

type terminalSize struct {
	Rows, Cols, X, Y uint16
}

// ioctlFile runs an ioctl through the runtime poller so blocked reads on the
// same file still return when it is closed.
func ioctlFile(file *os.File, request, arg uintptr) error {
	raw, err := file.SyscallConn()
	if err != nil {
		return err
	}
	var callErr error
	if err := raw.Control(func(fd uintptr) {
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, request, arg); errno != 0 {
			callErr = errno
		}
	}); err != nil {
		return err
	}
	return callErr
}

func getTerminalSize(file *os.File) (terminalSize, error) {
	var size terminalSize
	err := ioctlFile(file, syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&size)))
	return size, err
}

func setTerminalSize(file *os.File, size terminalSize) error {
	return ioctlFile(file, syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&size)))
}

// makeRaw puts a terminal into cfmakeraw mode and returns its prior state.
func makeRaw(file *os.File) (*syscall.Termios, error) {
	var original syscall.Termios
	if err := ioctlFile(file, ioctlGetTermios, uintptr(unsafe.Pointer(&original))); err != nil {
		return nil, err
	}
	raw := original
	raw.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP |
		syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	raw.Oflag &^= syscall.OPOST
	raw.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	raw.Cflag &^= syscall.CSIZE | syscall.PARENB
	raw.Cflag |= syscall.CS8
	raw.Cc[syscall.VMIN] = 1
	raw.Cc[syscall.VTIME] = 0
	if err := ioctlFile(file, ioctlSetTermios, uintptr(unsafe.Pointer(&raw))); err != nil {
		return nil, err
	}
	return &original, nil
}

func restoreTerminal(file *os.File, state *syscall.Termios) {
	if state != nil {
		_ = ioctlFile(file, ioctlSetTermios, uintptr(unsafe.Pointer(state)))
	}
}
