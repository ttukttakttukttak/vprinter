//go:build !windows

package converter

import "os/exec"

func hideWindowIfWindows(cmd *exec.Cmd) {}
