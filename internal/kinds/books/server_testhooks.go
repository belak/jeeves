//go:build testhooks

package books

import (
	"errors"
	"os"
	"time"
)

// hcServer returns the fake server of a test. This build has no other, so that
// it never reaches the real Hardcover.
func hcServer() (string, time.Duration, error) {
	url := os.Getenv("JEEVES_HARDCOVER_URL")
	if url == "" {
		return "", 0, errors.New("JEEVES_HARDCOVER_URL isn't set")
	}
	return url, 0, nil
}
