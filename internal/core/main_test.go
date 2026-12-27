//go:build testhooks

package core_test

import (
	"fmt"
	"os"
	"syscall"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(runMain(m)) }

func runMain(m *testing.M) int {
	cache, err := os.MkdirTemp("", "jeeves-core")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(cache) }()
	for name, value := range map[string]string{
		// The tests must not touch the user's cache.
		"XDG_CACHE_HOME": cache,
		// With test hooks, flush as on a disk that can't empty its own cache.
		"JEEVES_FAIL_AT": fmt.Sprintf("1:%d", syscall.ENOTSUP),
	} {
		if err := os.Setenv(name, value); err != nil {
			panic(err)
		}
	}
	return m.Run()
}
