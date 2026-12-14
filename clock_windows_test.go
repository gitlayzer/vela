package main

import (
	"syscall"
	"time"
	"unsafe"
)

// Windows amd64 time.Now may advance in coarse ticks, resulting in zero-duration
// HTTP samples. Use the high-resolution performance counter for per-request timing.
var kernel = syscall.NewLazyDLL("kernel32.dll")
var qpc = kernel.NewProc("QueryPerformanceCounter")
var freq = readCounter(kernel.NewProc("QueryPerformanceFrequency"))
var epoch = readCounter(qpc)

func readCounter(proc *syscall.LazyProc) int64 {
	var n int64
	if ok, _, _ := proc.Call(uintptr(unsafe.Pointer(&n))); ok == 0 {
		panic("performance counter unavailable")
	}
	return n
}
func sampleTime() time.Duration {
	ticks := readCounter(qpc) - epoch
	return time.Duration(ticks/freq)*time.Second + time.Duration(ticks%freq)*time.Second/time.Duration(freq)
}
