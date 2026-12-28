//go:build !unix

package local

import (
	"os/exec"
)

func configureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.WaitDelay = outputGrace
}
