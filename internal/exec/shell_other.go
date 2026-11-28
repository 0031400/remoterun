//go:build !windows

package exec

import (
	osexec "os/exec"
)

func autoShells() []string {
	return []string{"bash", "sh"}
}

func shellArgs(_, command string) []string {
	return []string{"-c", command}
}

// AvailableShells lists the shells found on this host, for host_info.
func AvailableShells() []string {
	var out []string
	for _, name := range []string{"bash", "sh", "zsh", "dash"} {
		if p, err := osexec.LookPath(name); err == nil {
			out = append(out, p)
		}
	}
	return out
}
