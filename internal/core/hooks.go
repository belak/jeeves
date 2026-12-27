//go:build !testhooks

package core

// crashPoint and failPoint are where tests interrupt a run.
func crashPoint()      {}
func failPoint() error { return nil }
