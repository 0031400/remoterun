//go:build windows

package exec

import (
	"strings"
	"syscall"
	"unicode/utf8"
	"unsafe"
)

const cpOEMCP = 1 // the OEM code page (936 on Chinese Windows)

var (
	kernel32                = syscall.NewLazyDLL("kernel32.dll")
	procMultiByteToWideChar = kernel32.NewProc("MultiByteToWideChar")
)

// decode prefers UTF-8 and falls back to the console OEM code page, which is
// what Windows shells emit when stdout is redirected.
func decode(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if utf8.Valid(b) {
		return string(b)
	}
	n, _, _ := procMultiByteToWideChar.Call(
		cpOEMCP, 0,
		uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)),
		0, 0,
	)
	if n == 0 || n > 1<<24 {
		return strings.ToValidUTF8(string(b), "�")
	}
	wide := make([]uint16, n)
	procMultiByteToWideChar.Call(
		cpOEMCP, 0,
		uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)),
		uintptr(unsafe.Pointer(&wide[0])), uintptr(n),
	)
	return syscall.UTF16ToString(wide)
}
