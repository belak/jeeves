//go:build !testhooks

package books

import (
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestRegularBuildIgnoresTestServers(t *testing.T) {
	t.Setenv("JEEVES_HARDCOVER_URL", "http://127.0.0.1:1")
	_, _, err := hcServer()
	assert.Error(t, err)
}
