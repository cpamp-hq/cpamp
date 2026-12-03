//go:build !linux

package upgrade

import "io"

// preserveTargetOwnershipOnExit is a no-op outside Linux, where cross-UID
// container root/non-root target sidecar ownership drift does not apply.
func preserveTargetOwnershipOnExit(string, io.Writer) func() error {
	return func() error { return nil }
}

// ownershipGuardAcquired is the platform-independent entry point the
// subcommands call after they resolved their target and took its lock.
func ownershipGuardAcquired(targetRoot string, stderr io.Writer) func() error {
	return preserveTargetOwnershipOnExit(targetRoot, stderr)
}
