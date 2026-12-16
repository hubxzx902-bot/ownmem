//go:build !unix

package ownmem

import "os/exec"

func detachProcess(cmd *exec.Cmd) {}
