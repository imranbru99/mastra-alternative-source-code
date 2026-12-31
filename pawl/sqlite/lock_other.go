//go:build !unix || aix || solaris

package sqlite

import "os"

// Without locks a dead process is only recognised by its silence.
func hold(*os.File) error { return nil }
func free(*os.File) bool  { return false }
