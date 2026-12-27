//go:build testhooks

package core

// AtEveryCrashPoint calls do wherever run could be killed. Tests that use it
// can't be parallel.
func AtEveryCrashPoint(do, run func()) {
	atCrashPoint = do
	defer func() { atCrashPoint = func() {} }()
	run()
}
