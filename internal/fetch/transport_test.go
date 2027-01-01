package fetch

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// The hosts don't exist, so nothing is asked even if this fails.
func TestTestsOnlyConnectToThisMachine(t *testing.T) {
	t.Parallel()
	redirects := httptest.NewServer(http.RedirectHandler(
		"http://source.invalid/a", http.StatusFound))
	t.Cleanup(redirects.Close)
	for name, url := range map[string]string{
		"a name":           "http://source.invalid",
		"a name, over TLS": "https://source.invalid",
		"an address":       "http://192.0.2.1",
		"a redirect":       redirects.URL,
	} {
		_, err := New(Source{Name: "test", URL: url}).Get("a", Cache{}, all)
		assert.IsError(t, err, ErrElsewhere, "%s", name)
		assert.Contains(t, err.Error(), "tests can't connect to", "%s", name)

		_, err = (&http.Client{Transport: Transport()}).Get(url)
		assert.IsError(t, err, ErrElsewhere, "%s", name)
	}
}

func TestTestsConnectToThisMachine(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("here"))
		}))
	t.Cleanup(server.Close)
	body, err := New(Source{Name: "test", URL: server.URL}).
		Get("a", Cache{}, all)
	assert.NoError(t, err)
	assert.Equal(t, "here", string(body))
}
