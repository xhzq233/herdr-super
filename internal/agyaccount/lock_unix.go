//go:build unix

package agyaccount

import (
	"errors"
	"syscall"
)

func flockExclusive(fd uintptr) error {
	for {
		err := syscall.Flock(int(fd), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

func funlock(fd uintptr) error {
	for {
		err := syscall.Flock(int(fd), syscall.LOCK_UN)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}
