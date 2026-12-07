//go:build !linux && !darwin

package web

import "os"

func fileCtimeNano(info os.FileInfo) int64 {
	return info.ModTime().UnixNano()
}

func fileIno(_ os.FileInfo) uint64 {
	return 0
}
