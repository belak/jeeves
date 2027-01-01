//go:build testhooks

package core

// AtEveryCrashPoint calls do wherever run could be killed. Tests that use it
// can't be parallel.
func AtEveryCrashPoint(do, run func()) {
	atCrashPoint = do
	defer func() { atCrashPoint = func() {} }()
	run()
}

// AtRunPoint calls do with the path whenever run gets to this point. Tests that
// use it can't be parallel.
func AtRunPoint(point string, do func(path string), run func()) {
	atRunPoint = func(at, path string) {
		if at == point {
			do(path)
		}
	}
	defer func() { atRunPoint = func(string, string) {} }()
	run()
}

// WithFlush makes flushes fail with what flush returns while run runs. Tests
// that use it can't be parallel.
func WithFlush(flush func() error, run func()) {
	atFlush = flush
	defer func() { atFlush = func() error { return nil } }()
	run()
}
