//go:build testhooks

package core

import (
	"os"
	"strconv"
	"strings"
	"syscall"
)

var crashes, flushes int

// crashPoint kills the process at the nth call, for JEEVES_CRASH_AT=n.
func crashPoint() {
	crashes++
	if os.Getenv("JEEVES_CRASH_AT") == strconv.Itoa(crashes) {
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	}
}

// failPoint fails from the nth call on, for JEEVES_FAIL_AT=n:errno.
func failPoint() error {
	flushes++
	at, number, ok := strings.Cut(os.Getenv("JEEVES_FAIL_AT"), ":")
	n, err := strconv.Atoi(at)
	code, codeErr := strconv.Atoi(number)
	if ok && err == nil && codeErr == nil && flushes >= n {
		return syscall.Errno(code)
	}
	return nil
}

// pretendFAT says whether JEEVES_FAT names a folder holding path.
func pretendFAT(path string) bool {
	folder := os.Getenv("JEEVES_FAT")
	return folder != "" && strings.HasPrefix(path, folder+"/")
}
