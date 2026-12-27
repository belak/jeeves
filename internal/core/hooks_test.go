//go:build !testhooks

package core

import (
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestRegularBuildIgnoresTestHooks(t *testing.T) {
	fat := t.TempDir()
	t.Setenv("JEEVES_CRASH_AT", "1")
	t.Setenv("JEEVES_FAIL_AT", "1:28")
	t.Setenv("JEEVES_RUN_AT", "staged:exit 1")
	t.Setenv("JEEVES_FAT", fat)
	t.Setenv("JEEVES_FREE", "0")

	crashPoint()
	runPoint("staged", fat)
	assert.NoError(t, failPoint())
	assert.False(t, pretendFAT(fat))
	assert.Equal(t, "", pretendFree())
	assert.IsError(t, refusedByFAT(fat, syscall.EPERM), syscall.EPERM)
}
