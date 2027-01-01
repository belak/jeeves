package music

import (
	"encoding/json"
	"errors"
	"strings"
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

func TestResponsesThatAreNoUse(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"<html>", "", `{"id": "`, `{} {}`} {
		_, err := readRelease([]byte(body))
		assert.Error(t, err, "%q", body)
		assert.HasPrefix(t, err.Error(), "can't read from MusicBrainz: ")
		assert.False(t, errors.Is(err, errUnusable), "%q", body)
		_, err = readSearch([]byte(body))
		assert.Error(t, err, "%q", body)
		assert.HasPrefix(t, err.Error(), "can't read from MusicBrainz: ")
	}
	// One broken release doesn't hide others that a search found.
	_, err := readRelease([]byte("{}"))
	assert.IsError(t, err, errUnusable)
	_, err = readSearch([]byte(`{"releases": [{}]}`))
	assert.EqualError(t, err,
		"can't read from MusicBrainz: the response isn't a release")
}
