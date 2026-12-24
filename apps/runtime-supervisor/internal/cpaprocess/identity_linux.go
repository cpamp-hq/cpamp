//go:build linux

package cpaprocess

import (
	"os/exec"
	"syscall"
)

const platformSupportsCredentialSwitching = true

// SupportsCredentialSwitching reports whether the current OS supports
// dropping CPA child process credentials via ChildIdentity.
func SupportsCredentialSwitching() bool {
	return platformSupportsCredentialSwitching
}

func applyChildIdentity(cmd *exec.Cmd, identity ChildIdentity) error {
	if err := identity.validate(); err != nil {
		return err
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{
			Uid:    identity.UID,
			Gid:    identity.GID,
			Groups: []uint32{identity.GID},
		},
	}
	return nil
}
