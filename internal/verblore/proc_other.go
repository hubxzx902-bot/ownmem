//go:build !unix && !windows

package verblore

import "os/exec"

func detachProcess(cmd *exec.Cmd) {}
