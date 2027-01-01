package music

import (
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/fetch"
)

// The hosts don't exist, so nothing is asked even if this fails.
func TestTestsOnlyConnectToThisMachine(t *testing.T) {
	t.Parallel()
	_, err := newMBClient("http://musicbrainz.invalid", 0).
		release(releaseID, fetch.Cache{})
	assert.IsError(t, err, fetch.ErrElsewhere)

	_, err = download("http://archive.invalid/x", timeout, maxListing)
	assert.IsError(t, err, fetch.ErrElsewhere)
}
