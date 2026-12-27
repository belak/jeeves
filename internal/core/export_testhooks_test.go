//go:build testhooks

package core

// AtEveryCrashPoint calls do wherever run could be killed. Tests that use it
// can't be parallel.
func AtEveryCrashPoint(do, run func()) {
	atCrashPoint = do
	defer func() { atCrashPoint = func() {} }()
	run()
}

// WithFlush makes flushes fail with what flush returns while run runs. Tests
// that use it can't be parallel.
func WithFlush(flush func() error, run func()) {
	atFlush = flush
	defer func() { atFlush = func() error { return nil } }()
	run()
}
