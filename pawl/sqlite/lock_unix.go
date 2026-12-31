//go:build unix && !aix && !solaris

package sqlite

import (
	"os"
	"syscall"
)

// hold locks a file until the process ends.
func hold(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }

// free reports whether nobody holds the file.
func free(f *os.File) bool { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil }
