//go:build !testhooks

package music

import (
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestRegularBuildIgnoresTestServers(t *testing.T) {
	t.Setenv("JEEVES_MUSICBRAINZ_URL", "http://127.0.0.1:1")
	t.Setenv("JEEVES_COVERART_URL", "http://127.0.0.1:1")
	_, _, err := mbServer()
	assert.Error(t, err)
	_, err = caaServer()
	assert.Error(t, err)
}
