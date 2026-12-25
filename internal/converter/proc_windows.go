//go:build windows

package converter

import (
	"os/exec"
	"syscall"
)

func hideWindowIfWindows(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
}
