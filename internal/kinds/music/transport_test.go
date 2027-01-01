package music

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// The hosts don't exist, so nothing is asked even if this fails.
func TestTestsOnlyConnectToThisMachine(t *testing.T) {
	t.Parallel()
	const refused = "tests can't connect to"
	redirects := httptest.NewServer(http.RedirectHandler(
		"http://musicbrainz.invalid/a", http.StatusFound))
	t.Cleanup(redirects.Close)
	for name, url := range map[string]string{
		"a name":     "http://musicbrainz.invalid",
		"an address": "http://192.0.2.1",
		"a redirect": redirects.URL,
	} {
		var out map[string]any
		_, err := newMBClient(url, 0).get("a", &out)
		assert.Error(t, err, "%s", name)
		assert.Contains(t, err.Error(), refused, "%s", name)
	}

	_, err := download("http://archive.invalid/x", timeout, maxListing)
	assert.IsError(t, err, errElsewhere)
}
