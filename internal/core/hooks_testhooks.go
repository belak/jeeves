//go:build testhooks

package core

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var crashes, flushes int

// crashPoint kills the process at the nth call, for JEEVES_CRASH_AT=n.
func crashPoint() {
	crashes++
	if os.Getenv("JEEVES_CRASH_AT") == strconv.Itoa(crashes) {
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		// Not select {}, which Go can report as a deadlock first.
		for {
			time.Sleep(time.Second)
		}
	}
}

// runPoint runs a shell command on path when the run gets to a point, for
// JEEVES_RUN_AT=point:command.
func runPoint(point, path string) {
	at, command, _ := strings.Cut(os.Getenv("JEEVES_RUN_AT"), ":")
	if at != point {
		return
	}
	cmd := exec.Command("sh", "-c", command, "sh", path)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		panic(err)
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
