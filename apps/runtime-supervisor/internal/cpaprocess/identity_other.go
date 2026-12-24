//go:build !linux

package cpaprocess

import (
	"fmt"
	"os/exec"
)

const platformSupportsCredentialSwitching = false

// SupportsCredentialSwitching reports whether the current OS supports
// dropping CPA child process credentials via ChildIdentity.
func SupportsCredentialSwitching() bool {
	return platformSupportsCredentialSwitching
}

func applyChildIdentity(_ *exec.Cmd, identity ChildIdentity) error {
	if err := identity.validate(); err != nil {
		return err
	}
	return fmt.Errorf("%w: credential switching is unsupported on this platform", ErrInvalidIdentity)
}
