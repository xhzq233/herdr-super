package terminal

import (
	"bytes"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

const (
	ioctlGetTermios = syscall.TIOCGETA
	ioctlSetTermios = syscall.TIOCSETA
)

func openPTY() (*os.File, string, error) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, "", err
	}
	var name [128]byte
	for _, step := range []struct {
		request uintptr
		arg     uintptr
	}{
		{syscall.TIOCPTYGRANT, 0},
		{syscall.TIOCPTYUNLK, 0},
		{syscall.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name[0]))},
	} {
		if err := ioctlFile(master, step.request, step.arg); err != nil {
			master.Close()
			return nil, "", fmt.Errorf("prepare pty: %w", err)
		}
	}
	if end := bytes.IndexByte(name[:], 0); end >= 0 {
		return master, string(name[:end]), nil
	}
	master.Close()
	return nil, "", fmt.Errorf("pty name is not terminated")
}
