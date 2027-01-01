//go:build testhooks

package e2e

// What is asked of MusicBrainz, and when what it said before is enough.

import (
	"os"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestWhatMusicBrainzCanGetWrong(t *testing.T) {
	t.Parallel()
	l, s := rip(t), newServer(t)
	const failed = "error: can't read from MusicBrainz: "
	twice := strings.ReplaceAll(release, `"position": 2`, `"position": 1`)
	for _, c := range []struct {
		answer answer
		want   string
	}{
		{answer{404, "{}"}, "error: musicbrainz:" + releaseID + " doesn't exist\n"},
		{answer{500, "{}"}, failed + "the server answered 500 Internal Server Error\n"},
		{answer{503, "{}"}, failed + "the server answered 503 Service Unavailable\n"},
		{answer{200, "<html>"}, failed +
			"invalid character '<' looking for beginning of value\n"},
		{answer{200, ""}, failed + "unexpected end of JSON input\n"},
		{answer{200, "{}"}, failed + "the response isn't a release\n"},
		{answer{200, twice}, failed + "it lists two tracks as 1-01\n"},
	} {
		s.mu.Lock()
		s.lookups[releaseID] = c.answer
		s.mu.Unlock()
		assert.Equal(t, c.want, s.fails(l, importRip...))
	}
	s.mu.Lock()
	delete(s.lookups, releaseID)
	s.merged[releaseID] = releaseID
	s.mu.Unlock()
	out := s.fails(l, importRip...)
	assert.HasPrefix(t, out, failed+"Get ")
	assert.HasSuffix(t, out, ": stopped after 10 redirects\n")
}

const lookup = "/ws/2/release/" + releaseID

// looked lists the releases that were looked up since the last time.
func (s *server) looked() []string {
	var out []string
	for _, request := range s.requests() {
		path, _, _ := strings.Cut(request, "?")
		out = append(out, path)
	}
	return out
}

func TestImportUsesWhatItWasToldBefore(t *testing.T) {
	t.Parallel()
	l, s := rip(t), newServer(t)
	dryRun := []string{"import", "--dry-run", "--metadata", releaseID, "../rip"}
	assert.Contains(t, s.run(l, dryRun...), "Test Release")
	assert.Equal(t, []string{lookup}, s.looked())

	// A correction only shows when asked for, and is then kept.
	s.set(releaseID, strings.ReplaceAll(release, "Test Release", "Corrected"))
	assert.Contains(t, s.run(l, dryRun...), "Test Release")
	assert.Zero(t, s.looked())
	assert.Contains(t, s.run(l, append(dryRun, "--refresh")...), "Corrected")
	assert.Equal(t, []string{lookup}, s.looked())
	assert.Contains(t, s.run(l, importRip...), "imported The Band & Guest/Corrected")
	assert.Zero(t, s.looked())
}

func TestSearchesAreKeptUnlessTheyFindNothing(t *testing.T) {
	t.Parallel()
	l, s := rip(t), newServer(t)
	s.mu.Lock()
	clear(s.releases)
	s.mu.Unlock()
	search := func(flags ...string) (string, []string) {
		out := s.typed(l, "", "Test / Band\n\n",
			append([]string{"import", "../rip"}, flags...)...)
		return out, s.looked()
	}
	for range 2 {
		_, asked := search()
		assert.Equal(t, []string{"/ws/2/release"}, asked)
	}
	s.set(otherID, otherRelease())
	out, asked := search()
	assert.Contains(t, out, "1. Test Release")
	assert.NotZero(t, asked)
	out, asked = search()
	assert.Contains(t, out, "1. Test Release")
	assert.Zero(t, asked)
	_, asked = search("--refresh")
	assert.NotZero(t, asked)
}

func TestOnlyUpdateAlwaysAsks(t *testing.T) {
	t.Parallel()
	l, s := rip(t), newServer(t)
	s.run(l, importRip...)
	s.requests()
	s.set(releaseID, strings.ReplaceAll(release, "Test Release", "Corrected"))
	s.run(l, "status")
	assert.Contains(t, s.run(l, "fix", "--yes"), "no changes")
	assert.Zero(t, s.looked())
	for range 2 {
		out := s.run(l, "update", "--dry-run")
		assert.Contains(t, out, "+ Corrected")
		assert.Equal(t, []string{lookup}, s.looked())
	}
	// Two items of the same release are one request.
	assert.NoError(t, os.CopyFS(l.path("Copy"), os.DirFS(l.path(target))))
	s.run(l, "update", "--dry-run")
	assert.Equal(t, []string{lookup}, s.looked())
}
