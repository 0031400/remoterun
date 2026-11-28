//go:build windows

package exec

import (
	osexec "os/exec"
	"strings"
)

func autoShells() []string {
	return []string{"pwsh", "powershell", "cmd"}
}

func shellArgs(base, command string) []string {
	switch strings.ToLower(base) {
	case "pwsh", "pwsh.exe", "powershell", "powershell.exe":
		return []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", command}
	case "cmd", "cmd.exe":
		return []string{"/d", "/s", "/c", command}
	default:
		return []string{"-c", command}
	}
}

// AvailableShells lists the shells found on this host, for host_info.
func AvailableShells() []string {
	var out []string
	for _, name := range []string{"pwsh", "powershell", "cmd", "bash"} {
		if p, err := osexec.LookPath(name); err == nil {
			out = append(out, p)
		}
	}
	return out
}
