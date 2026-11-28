//go:build windows

package exec

import (
	"os"
	osexec "os/exec"
	"strconv"
	"syscall"
	"time"
)

func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// killTree kills the process and its descendants with taskkill, falling back
// to Process.Kill. Retries catch children that were forked concurrently.
func killTree(p *os.Process) {
	if p == nil {
		return
	}
	for i := 0; i < 3; i++ {
		cmd := osexec.Command("taskkill", "/PID", strconv.Itoa(p.Pid), "/T", "/F")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		if err := cmd.Run(); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = p.Kill()
}
