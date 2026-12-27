//go:build !testhooks

package core

// crashPoint, failPoint, and runPoint are where tests interrupt a run, and
// pretendFAT is how they get a FAT filesystem.
func crashPoint()             {}
func failPoint() error        { return nil }
func runPoint(string, string) {}
func pretendFAT(string) bool  { return false }
