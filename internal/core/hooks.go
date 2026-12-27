//go:build !testhooks

package core

// crashPoint, failPoint, and runPoint are where tests interrupt a run, and the
// others are how they get a FAT filesystem and a full disk.
func crashPoint()             {}
func failPoint() error        { return nil }
func runPoint(string, string) {}
func pretendFAT(string) bool  { return false }
func pretendFree() string     { return "" }

func refusedByFAT(_ string, err error) error { return err }
