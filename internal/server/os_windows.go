//go:build windows

package server

import (
	"fmt"
	"syscall"
	"unsafe"
)

// RtlGetVersion reports the real version; the legacy GetVersion API lies
// (it still answers 6.2 on Windows 10+).
var (
	ntdll             = syscall.NewLazyDLL("ntdll.dll")
	procRtlGetVersion = ntdll.NewProc("RtlGetVersion")
)

type osVersionInfoW struct {
	OSVersionInfoSize uint32
	MajorVersion      uint32
	MinorVersion      uint32
	BuildNumber       uint32
	PlatformID        uint32
	CSDVersion        [128]uint16
}

func osVersion() string {
	var info osVersionInfoW
	info.OSVersionInfoSize = uint32(unsafe.Sizeof(info))
	if r, _, _ := procRtlGetVersion.Call(uintptr(unsafe.Pointer(&info))); r != 0 {
		return ""
	}
	if info.MajorVersion == 0 {
		return ""
	}
	return fmt.Sprintf("%d.%d.%d", info.MajorVersion, info.MinorVersion, info.BuildNumber)
}
