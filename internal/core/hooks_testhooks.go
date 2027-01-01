//go:build testhooks

package core

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

var crashes, flushes atomic.Int64

// atCrashPoint is what a test in this process does at each crash point,
// atRunPoint what it does when a run gets to a named point, and atFlush what it
// makes of each flush.
var (
	atCrashPoint = func() {}
	atRunPoint   = func(point, path string) {}
	atFlush      = func() error { return nil }
)

// crashPoint kills the process at the nth call, for JEEVES_CRASH_AT=n.
func crashPoint() {
	atCrashPoint()
	n := crashes.Add(1)
	if os.Getenv("JEEVES_CRASH_AT") == strconv.FormatInt(n, 10) {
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
	atRunPoint(point, path)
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
	if err := atFlush(); err != nil {
		return err
	}
	flushed := flushes.Add(1)
	at, number, ok := strings.Cut(os.Getenv("JEEVES_FAIL_AT"), ":")
	n, err := strconv.Atoi(at)
	code, codeErr := strconv.Atoi(number)
	if ok && err == nil && codeErr == nil && flushed >= int64(n) {
		return syscall.Errno(code)
	}
	return nil
}

// refusedByFAT returns what a call for path that FAT can't do gives: err, or
// that it isn't supported if JEEVES_FAT holds path.
func refusedByFAT(path string, err error) error {
	if pretendFAT(path) {
		return syscall.ENOTSUP
	}
	return err
}

// pretendFree is what JEEVES_FREE says is free on the disk, if anything.
func pretendFree() string { return os.Getenv("JEEVES_FREE") }

// pretendFAT says whether JEEVES_FAT names a folder holding path.
func pretendFAT(path string) bool {
	folder := os.Getenv("JEEVES_FAT")
	return folder != "" && strings.HasPrefix(path, folder+"/")
}
