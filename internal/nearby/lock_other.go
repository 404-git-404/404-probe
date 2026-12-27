//go:build !unix

package nearby

import "os"

// The nearby commands run on Linux only; elsewhere there is nothing to lock.
func (e *Env) lock(string, bool) (func(), error) { return func() {}, nil }

func sameOwner(os.FileInfo, int) bool { return true }
