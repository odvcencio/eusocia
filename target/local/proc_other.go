//go:build !unix

package local

import (
	"os/exec"
	"time"
)

func configureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.WaitDelay = 200 * time.Millisecond
}
