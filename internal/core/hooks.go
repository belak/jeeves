//go:build !testhooks

package core

// crashPoint and failPoint are where tests interrupt a run, and pretendFAT is
// how they get a FAT filesystem.
func crashPoint()            {}
func failPoint() error       { return nil }
func pretendFAT(string) bool { return false }
