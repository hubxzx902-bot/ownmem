//go:build !unix

package verblore

import "os/exec"

func detachProcess(cmd *exec.Cmd) {}
