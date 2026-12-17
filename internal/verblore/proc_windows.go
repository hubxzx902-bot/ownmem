//go:build windows

package verblore

import (
	"os/exec"
	"syscall"
)

func detachProcess(cmd *exec.Cmd) {
	// CREATE_NEW_PROCESS_GROUP (0x200) | DETACHED_PROCESS (0x8) prevents console
	// flashes and lets background spool flushing outlive the parent hook process.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: 0x00000200 | 0x00000008,
		HideWindow:    true,
	}
}
