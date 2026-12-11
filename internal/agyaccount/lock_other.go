//go:build !unix

package agyaccount

func flockExclusive(fd uintptr) error { return nil }

func funlock(fd uintptr) error { return nil }
