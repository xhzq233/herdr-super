//go:build darwin

package web

import (
	"os"
	"syscall"
)

func fileCtimeNano(info os.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		return st.Ctimespec.Nano()
	}
	return info.ModTime().UnixNano()
}

func fileIno(info os.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		return st.Ino
	}
	return 0
}
