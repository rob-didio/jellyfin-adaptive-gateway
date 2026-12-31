package main

import (
	"syscall"
	"unsafe"
)

var systemTimes = syscall.NewLazyDLL("kernel32.dll").NewProc("GetSystemTimes")

func counters() (uint64, uint64) {
	var idle, kernel, user uint64
	ok, _, _ := systemTimes.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user)))
	if ok == 0 {
		return 0, 0
	}
	return idle, kernel + user
}
