//go:build !unix || aix || solaris

package pawl

import "os"

// tryLock cannot lock files here. Take care yourself that only one process opens the journal.
func tryLock(*os.File) (bool, error) { return true, nil }

func syncDir(string) error { return nil }
