//go:build testhooks

package music_test

// What the Cover Art Archive can answer, on a server that all tests share.
// Each release has an ID of its own.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/kinds/music"
)

var (
	archive *httptest.Server
	answers sync.Map // by path
	lastID  struct {
		sync.Mutex
		n int
	}
)

func answer(w http.ResponseWriter, r *http.Request) {
	if handler, ok := answers.Load(r.URL.Path); ok {
		handler.(http.HandlerFunc)(w, r)
		return
	}
	http.NotFound(w, r)
}

func newRelease() string {
	lastID.Lock()
	defer lastID.Unlock()
	lastID.n++
	return fmt.Sprintf("%08d-2222-3333-4444-555555555555", lastID.n)
}

func sends(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func redirects(to string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, to, http.StatusFound)
	}
}

// supply asks for the cover of a new release with this listing, in which "@"
// is where its images are, and these images.
func supply(
	listing http.HandlerFunc, images map[string]http.HandlerFunc,
) (string, error) {
	id := newRelease()
	if listing != nil {
		answers.Store("/release/"+id, listing)
	}
	for name, image := range images {
		answers.Store("/release/"+id+"/"+name, image)
	}
	got, err := music.Kind{}.Supply("musicbrainz:" + id)
	if got == nil {
		return "", err
	}
	return string(got.Content), err
}

func lists(images string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"images": [` + strings.ReplaceAll(images, "@",
			"http://coverartarchive.org"+r.URL.Path+"/") + `]}`))
	}
}

const oneFront = `{"front": true, "approved": true, "image": "@1.jpg"}`

func TestWhichImageOfAReleaseIsUsed(t *testing.T) {
	t.Parallel()
	image := jpg(100, 100, 1)
	for name, c := range map[string]struct {
		listing http.HandlerFunc
		want    string
	}{
		"an approved front": {lists(`
			{"id": 1, "front": false, "approved": true, "image": "@bad"},
			{"id": "2", "front": true, "approved": false, "image": "@bad"},
			{"front": true, "approved": true, "image": "@good"},
			{"front": true, "approved": true, "image": "@bad"}`), image},
		"the first front": {lists(`{"front": true, "image": "@good"},
			{"front": true, "approved": false, "image": "@bad"}`), image},
		"no front":   {lists(`{"front": false, "image": "@bad"}`), ""},
		"no images":  {sends(200, `{"images": null}`), ""},
		"no release": {nil, ""},
	} {
		// The archive sends its images from elsewhere.
		got, err := supply(c.listing, map[string]http.HandlerFunc{
			"good": redirects("stored"), "stored": sends(200, image),
			"bad": sends(500, ""),
		})
		assert.NoError(t, err, "%s", name)
		assert.True(t, got == c.want, "%s", name)
	}
}

func TestProblemsWithTheArchive(t *testing.T) {
	t.Parallel()
	image := func(h http.HandlerFunc) map[string]http.HandlerFunc {
		return map[string]http.HandlerFunc{"1.jpg": h}
	}
	const unusable = "its image can't be used"
	for name, c := range map[string]struct {
		listing http.HandlerFunc
		images  map[string]http.HandlerFunc
		want    string
	}{
		"busy": {sends(503, "raw \x1b[31m text"), nil,
			"the server answered 503"},
		"an HTML page": {sends(200, "<html>raw \x1b[31m</html>"), nil,
			"its list of images can't be read"},
		"a missing image": {lists(oneFront), nil,
			"the image that it lists isn't there"},
		"a cut connection": {lists(oneFront), image(
			func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "99999999")
				_, _ = w.Write([]byte("raw"))
			}), "the connection was lost"},
		"too large": {lists(oneFront), image(
			func(w http.ResponseWriter, _ *http.Request) {
				zeros := make([]byte, 1<<20)
				for range 65 {
					if _, err := w.Write(zeros); err != nil {
						return
					}
				}
			}), "larger than 64 MiB"},
		"redirects without end": {lists(oneFront), image(redirects("1.jpg")),
			"too many redirects"},
		"a redirect to a file": {lists(oneFront),
			image(redirects("file:///etc/hosts")), "isn't on the web"},
		"an image that is a file": {
			lists(`{"front": true, "image": "file:///x"}`), nil,
			"isn't on the web"},
		// The name can't resolve, so nothing is reached either way.
		"another server": {
			lists(`{"front": true, "image": "http://archive.invalid/x"}`), nil,
			"it points to another server"},
		"a redirect to another server": {lists(oneFront),
			image(redirects("http://archive.invalid/x")),
			"it points to another server"},
		"not an image": {lists(oneFront), image(sends(200, "%PDF-1.4")),
			unusable},
		"nothing": {lists(oneFront), image(sends(200, "")), unusable},
		"a damaged image": {lists(oneFront),
			image(sends(200, cut(jpg(900, 900, 2)))), unusable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := supply(c.listing, c.images)
			assert.Equal(t, "", got)
			assert.Error(t, err)
			assert.Contains(t, err.Error(),
				"can't read from the Cover Art Archive: release ")
			assert.Contains(t, err.Error(), c.want)
			assert.NotContains(t, err.Error(), "raw")
		})
	}
}

func TestAnArchiveThatDoesNotAnswer(t *testing.T) {
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	hangs := func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		select {
		case <-done:
		case <-r.Context().Done():
		}
	}
	t.Setenv("JEEVES_COVERART_TIMEOUT", "100ms")
	_, err := supply(hangs, nil)
	assert.Contains(t, err.Error(), "it took too long")
	t.Setenv("JEEVES_COVERART_URL", "http://127.0.0.1:1")
	_, err = supply(nil, nil)
	assert.Contains(t, err.Error(), "the request failed")
	// A test build has no other address.
	t.Setenv("JEEVES_COVERART_URL", "")
	_, err = supply(nil, nil)
	assert.Contains(t, err.Error(), "JEEVES_COVERART_URL isn't set")
}
