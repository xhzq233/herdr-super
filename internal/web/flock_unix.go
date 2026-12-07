//go:build unix

package web

import (
	"errors"
	"os"
	"syscall"
)

const openNoFollowFlag = syscall.O_NOFOLLOW

func flockFile(fd uintptr, exclusive bool) error {
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	for {
		err := syscall.Flock(int(fd), how)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

func funlockFile(fd uintptr) error {
	for {
		err := syscall.Flock(int(fd), syscall.LOCK_UN)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

func accessDirWritable(dir string) bool {
	// W_OK | X_OK == 0x2 | 0x1 on POSIX (Linux and Darwin).
	return syscall.Access(dir, 0x3) == nil
}

func isSymlinkLoopErr(err error) bool {
	return errors.Is(err, syscall.ELOOP)
}

func isReadOnlyFSErr(err error) bool {
	return errors.Is(err, syscall.EROFS)
}

func isDirErr(err error) bool {
	return errors.Is(err, syscall.EISDIR)
}

func signalTerminate(p *os.Process) error {
	return p.Signal(syscall.SIGTERM)
}
