//go:build !testhooks

package books

import (
	"errors"
	"testing"
	"time"
)

// hcServer returns where Hardcover is, and how long it takes until one more
// request is allowed. A unit test gets neither.
func hcServer() (string, time.Duration, error) {
	if testing.Testing() {
		return "", 0, errors.New("tests can't use the real Hardcover")
	}
	return "https://api.hardcover.app/v1", time.Second, nil
}
