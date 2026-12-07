//go:build !unix

package web

import "os"

const openNoFollowFlag = 0

func flockFile(_ uintptr, _ bool) error { return nil }
func funlockFile(_ uintptr) error       { return nil }
func accessDirWritable(_ string) bool   { return true }
func isSymlinkLoopErr(_ error) bool     { return false }
func isReadOnlyFSErr(_ error) bool      { return false }
func isDirErr(_ error) bool             { return false }
func signalTerminate(p *os.Process) error {
	return p.Signal(os.Interrupt)
}
