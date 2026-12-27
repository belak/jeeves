package music

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

const releaseID = "11111111-2222-3333-4444-555555555555"

func TestMusicBrainzIDs(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		releaseID,
		" musicbrainz:" + releaseID + "\n",
		"https://musicbrainz.org/release/" + releaseID,
		"beta.musicbrainz.org/release/" + releaseID + "/discids?x#y",
		"HTTPS://MusicBrainz.org/RELEASE/" + strings.ToUpper(releaseID),
	} {
		id, group, ok := parseMBID(text)
		assert.True(t, ok, "%s", text)
		assert.False(t, group, "%s", text)
		assert.Equal(t, releaseID, id, "%s", text)
	}
	id, group, ok := parseMBID(
		"https://musicbrainz.org/release-group/" + releaseID)
	assert.True(t, ok && group)
	assert.Equal(t, releaseID, id)
	for _, text := range []string{
		"Kind of Blue", "",
		"https://musicbrainz.org/artist/" + releaseID,
		"https://example.com/release/" + releaseID,
		"https://notmusicbrainz.org/release/" + releaseID,
		releaseID + "0",
		releaseID + "/../x\ny",
	} {
		_, _, ok := parseMBID(text)
		assert.False(t, ok, "%q", text)
	}
}

func TestQuotesSearches(t *testing.T) {
	t.Parallel()
	assert.Equal(t, `"a \"b\" \\c"`, lucenePhrase(`a "b" \c`))
}

func TestMusicBrainzDates(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"1959-08-17": "1959-08-17", "1959": "1959", "1959-??-17": "1959",
		"1959-08-??": "1959-08", "????-08": "", "": "",
	} {
		assert.Equal(t, want, knownDate(in), "%q", in)
	}
}

func TestCredits(t *testing.T) {
	t.Parallel()
	var credits []mbCredit
	assert.NoError(t, json.Unmarshal([]byte(`[
		{"name": "Printed", "joinphrase": " feat. ",
		 "artist": {"id": "a", "name": "Own", "sort-name": "Own, S"}},
		{"name": "Company", "joinphrase": " (live)", "artist": {
			"id": "a0ef7e1d-44ff-4039-9435-7d5fefdeecc9",
			"name": "[theatre]", "sort-name": "[theatre]"}}
	]`), &credits))
	name, sort, ids := flatten(credits)
	assert.Equal(t, "Own feat. Company (live)", name)
	assert.Equal(t, "Own, S feat. Company (live)", sort)
	assert.Equal(t, 2, len(ids))
	assert.Equal(t,
		[]string{"Own", " feat. ", "Company (live)"}, alternate(credits))
}

// MusicBrainz sends null for much of what it doesn't know.
func TestMissingValues(t *testing.T) {
	t.Parallel()
	var release mbRelease
	assert.NoError(t, json.Unmarshal([]byte(`{"id": "r", "title": "T",
		"date": null, "country": null,
		"label-info": [{"catalog-number": null, "label": null}],
		"media": [
			{"position": 1, "format": null, "tracks": [
				{"id": "t", "position": 1, "title": "A",
				 "length": null, "recording": {"id": "x"}}],
			 "pregap": {"id": "p", "position": 0, "title": "P",
						"length": 5000}}]}`), &release))
	assert.Equal(t, "T | 1 track", release.describe())
	assert.Equal(t, 1, release.trackCount())
	assert.Equal(t, 1, release.pregapCount())
	parts := release.parts()
	assert.Equal(t, 2, len(parts))
	assert.Equal(t, core.FileKey("1-00"), parts[0].Key)
	assert.Equal(t, core.FileKey("1-01"), parts[1].Key)
	assert.Equal(t, core.Value(core.Int(0)), parts[0].Fields["number"])
	assert.Equal(t, 5*time.Second, parts[0].Length)
	assert.Equal(t, time.Duration(0), parts[1].Length)
}

// statuses answers each request with the next of these, and counts them.
func statuses(t *testing.T, list ...int) (string, *atomic.Int32) {
	t.Helper()
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			n := int(count.Add(1)) - 1
			status := list[min(n, len(list)-1)]
			if status == 0 { // Hang up without answering.
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					_ = conn.Close()
				}
				return
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte("{}"))
		}))
	t.Cleanup(server.Close)
	return server.URL, &count
}

func TestRequestsAreSpacedAndRetried(t *testing.T) {
	t.Parallel()
	const interval = 60 * time.Millisecond
	url, count := statuses(t, 200, 503, 200, 404)
	client := newMBClient(url, interval)
	get := func(path string) bool {
		var out map[string]any
		found, err := client.get(path, &out)
		assert.NoError(t, err)
		return found
	}

	start := time.Now()
	assert.True(t, get("a"))
	// Answered from memory, without another request.
	assert.True(t, get("a"))
	assert.Equal(t, int32(1), count.Load())
	assert.True(t, get("b"))
	assert.True(t, time.Since(start) >= 2*interval)
	assert.False(t, get("c"))
	assert.True(t, time.Since(start) >= 3*interval)
}

func TestALostConnectionIsRetried(t *testing.T) {
	t.Parallel()
	url, count := statuses(t, 0, 200)
	var out map[string]any
	found, err := newMBClient(url, time.Millisecond).get("a", &out)
	assert.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, int32(2), count.Load())
}

func TestARedirectWaitsToo(t *testing.T) {
	t.Parallel()
	const interval = 60 * time.Millisecond
	var asked []time.Time
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			asked = append(asked, time.Now())
			if r.URL.Path == "/a" {
				http.Redirect(w, r, "/b", http.StatusMovedPermanently)
				return
			}
			_, _ = w.Write([]byte("{}"))
		}))
	t.Cleanup(server.Close)
	var out map[string]any
	start := time.Now()
	found, err := newMBClient(server.URL, interval).get("a", &out)
	assert.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, 2, len(asked))
	assert.True(t, asked[1].Sub(start) >= interval)
}

func TestGivesUp(t *testing.T) {
	t.Parallel()
	for status, c := range map[int]struct {
		want     string
		requests int32
	}{
		503: {"503", 4}, 0: {"EOF", 4}, 500: {"500", 1},
	} {
		url, count := statuses(t, status)
		var out map[string]any
		_, err := newMBClient(url, time.Millisecond).get("a", &out)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "can't read from MusicBrainz")
		assert.Contains(t, err.Error(), c.want)
		assert.Equal(t, c.requests, count.Load(), "%d", status)
	}
}

func TestResponsesThatAreNoUse(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"garbage": "<html>", "empty": "", "cut": `{"id": "`,
		"trailing":  `{} {}`,
		"too large": `{"id": "` + strings.Repeat("x", maxResponse) + `"}`,
	} {
		server := httptest.NewServer(http.HandlerFunc(
			func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
		var out map[string]any
		_, err := newMBClient(server.URL, 0).get("a", &out)
		assert.Error(t, err, "%s", name)
		server.Close()
	}
}

// A server that never answers is given up on, and not asked again.
func TestAServerThatSaysNothing(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	client := newMBClient("http://"+listener.Addr().String(), 0)
	client.http.Timeout = 50 * time.Millisecond
	var out map[string]any
	start := time.Now()
	_, err = client.get("a", &out)
	assert.Error(t, err)
	assert.True(t, time.Since(start) < time.Second)
}

// Unit tests are never built to reach the real service.
func TestTestsCannotReachMusicBrainz(t *testing.T) {
	t.Parallel()
	_, _, err := mbServer()
	assert.Error(t, err)
}
