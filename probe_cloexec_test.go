package main

import (
	"syscall"
	"testing"
)

// The ICMP socket must not be inherited by external probers started while a
// round is open.
func TestICMPSocketIsCloseOnExec(t *testing.T) {
	fd, _, err := icmpSocket()
	if err != nil {
		t.Skipf("no ICMP socket here: %v", err)
	}
	defer syscall.Close(fd)
	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFD, 0)
	if errno != 0 {
		t.Fatal(errno)
	}
	if flags&syscall.FD_CLOEXEC == 0 {
		t.Fatal("ICMP socket is not close-on-exec")
	}
}
