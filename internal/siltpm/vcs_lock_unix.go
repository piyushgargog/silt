//go:build !windows

package siltpm

import (
	"golang.org/x/sys/unix"
	"os"
)

func tryVCSLock(file *os.File) (bool, error) {
	err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if err == unix.EWOULDBLOCK {
		return false, nil
	}
	return err == nil, err
}
