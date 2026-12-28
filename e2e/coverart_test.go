//go:build testhooks

package e2e

// Choosing covers on import and update, with a fake Cover Art Archive.

import (
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"
)

const (
	caaItem   = "The Band/Test Release (1999)"
	caaFirst  = "../rip/01. a.flac"
	caaSecond = "../rip/02. b.flac"
	outage    = "can't read from the Cover Art Archive: "
	listing   = "release/" + otherID
)

var (
	caaImport = []string{"import", "--yes", "--metadata", otherID, "../rip"}
	update    = []string{"update", "--yes"}
	switching = []string{"update", "--yes", "--metadata", releaseID}
)

// respond sets the archive's answer for a path.
func (s *server) respond(path string, h http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.covers[path] = h
}

func answers(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func redirects(to string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", to)
		w.WriteHeader(http.StatusFound)
	}
}

// setCover gives a release a front cover, listed after a back cover. As in the
// real archive, a redirect leads to the image.
func (s *server) setCover(id, image string) {
	base := s.url + "/caa/release/" + id
	s.respond("release/"+id, answers(200, `{"images": [
		{"id": 1, "front": false, "approved": true, "image": "`+base+`/1.jpg"},
		{"id": "2", "front": true, "approved": true, "image": "`+base+
		`/2.jpg"}]}`))
	s.respond("release/"+id+"/2.jpg", redirects(s.url+"/caa/stored/"+id))
	s.respond("stored/"+id, answers(200, image))
}

// coverRequests are the paths asked of the archive since the last time.
func (s *server) coverRequests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.coversAsked
	s.coversAsked = nil
	return out
}

// bare is a library beside a rip of two untagged FLACs, with these images.
func bare(t *testing.T, images map[string]string) library {
	t.Helper()
	l := newLibrary(t, music)
	l.flac(caaFirst, 1, nil)
	l.flac(caaSecond, 2, nil)
	for name, image := range images {
		l.write("../rip/"+name, image)
	}
	return l
}

// imported imports a rip as the second release, and checks that the input is
// left alone.
func (s *server) imported(l library) string {
	l.t.Helper()
	before := l.input()
	out := s.run(l, caaImport...)
	assert.Equal(l.t, before, l.input(), "the input is left alone")
	return out
}

// assertImages checks which images an item has, and that nothing is left to
// fix.
func (l library) assertImages(item string, want map[string]string) {
	l.t.Helper()
	got := map[string]string{}
	dir := l.path(item)
	for path, content := range snapshot(l.t, dir) {
		name := strings.TrimPrefix(path, dir+"/")
		if !strings.HasSuffix(name, ".flac") &&
			!strings.HasPrefix(name, ".jeeves/") {
			got[name] = content
		}
	}
	names := func(m map[string]string) []string {
		var out []string
		for name, content := range m {
			out = append(out, fmt.Sprintf("%s %d", name, len(content)))
		}
		slices.Sort(out)
		return out
	}
	assert.Equal(l.t, names(want), names(got))
	assert.True(l.t, fmt.Sprint(want) == fmt.Sprint(got), "the images differ")
	l.assertSettled()
}

// assertCovers checks that both files of an item have only this cover.
func (l library) assertCovers(cover string) {
	l.t.Helper()
	for _, name := range []string{"01. First.flac", "02. Other.flac"} {
		assert.Equal(l.t, only(cover), l.covers(caaItem+"/"+name), "%s", name)
	}
}

func TestUpdateGetsACoverForAnItemWithoutOne(t *testing.T) {
	t.Parallel()
	l, s := bare(t, nil), newServer(t)
	s.imported(l)
	lock := l.read(caaItem + "/.jeeves/lock.toml")
	image := pngImage(t, 1100, 1100, 1)
	s.setCover(otherID, image)
	s.coverRequests()

	// Neither of these asks for it.
	l.assertSettled()
	for _, args := range [][]string{{"status"}, {"fix", "--yes"}} {
		s.run(l, args...)
		assert.Equal(t, nil, s.coverRequests(), "%v", args)
	}

	before := snapshot(t, l.root)
	out := s.run(l, "update", "--dry-run")
	assert.Contains(t, out, fmt.Sprintf("  cover.png:\n    + 1100x1100 PNG, "+
		"%d bytes, from the Cover Art Archive\n", len(image)))
	assert.Contains(t, out, "cover:\n    + 1024x1024 JPEG")
	assert.Equal(t, before, snapshot(t, l.root))

	// It is only downloaded once.
	s.coverRequests()
	s.run(l, update...)
	assert.Equal(t, 3, len(s.coverRequests()))
	l.assertImages(caaItem, map[string]string{"cover.png": image})
	// The metadata is still the same.
	assert.Equal(t, lock, l.read(caaItem+"/.jeeves/lock.toml"))

	assert.Equal(t, "no changes\n", s.run(l, update...))
	assert.Equal(t, nil, s.coverRequests())
}

// embeddedOnly is an imported item without a cover file, whose first file
// embeds an image.
func (s *server) embeddedOnly(t *testing.T, image string) library {
	t.Helper()
	s.respond(listing, answers(404, ""))
	l := bare(t, nil)
	s.imported(l)
	l.embed(caaItem+"/01. First.flac", front(image))
	return l
}

func TestNewMetadataAndACoverAreApprovedTogether(t *testing.T) {
	t.Parallel()
	l, s := bare(t, nil), newServer(t)
	s.imported(l)
	image := jpg(t, 400, 400, 1)
	s.setCover(releaseID, image)
	// The other release has a track less, so the files are two of the three.
	out := s.run(l, switching...)
	assert.Contains(t, out, "  cover.jpg:\n    + 400x400 JPEG")
	assert.Contains(t, out, "The Band & Guest")
	l.assertSettled()
	assert.Equal(t, image, l.read(target+"/cover.jpg"))

	// With a cover file, new metadata doesn't ask.
	s.coverRequests()
	s.set(releaseID, strings.ReplaceAll(release, `"First"`, `"First!"`))
	s.run(l, update...)
	assert.Equal(t, nil, s.coverRequests())
	l.assertSettled()
}

// The archive is asked at most once, whatever is edited, and only when the
// settings need it.
func TestTheArchiveIsAskedOnceAndOnlyWhenNeeded(t *testing.T) {
	t.Parallel()
	archived := jpg(t, 500, 500, 1)
	s := newServer(t)
	s.setCover(otherID, archived)
	asking := []string{"import", "--metadata", otherID, "../rip"}
	track := appendText("[normalize]\nart = \"track\"")
	setArt := func(from, to string) string {
		return "sed -i.old 's/\"" + from + "\"$/\"" + to + "\"/' \"$1\"; " +
			"rm \"$1.old\""
	}

	l := bare(t, nil)
	l.write(".jeeves/library.toml", music+"\n[normalize]\nart = \"track\"\n")
	l.temporary()
	s.typeWith(l, asking, "n\n")
	assert.Equal(t, nil, s.coverRequests())

	s.typeWith(l, asking, "e\ne\ne\ny\n",
		appendText("[normalize]\nart = \"album\""),
		setArt("album", "track"), setArt("track", "album"))
	assert.Equal(t, 3, len(s.coverRequests()), "listing, redirect, image")
	l.assertCovers(archived)
	l.assertImages(caaItem, map[string]string{"cover.jpg": archived})

	// Asked before the edit that makes it unneeded.
	l = bare(t, nil)
	l.temporary()
	own := jpg(t, 100, 100, 2)
	l.embed(caaFirst, front(own))
	s.coverRequests()
	s.typeWith(l, asking, "e\ny\n", track)
	assert.Equal(t, 3, len(s.coverRequests()), "asked before the edit")
	assert.False(t, l.exists(caaItem+"/cover.jpg"))
	assert.Equal(t, only(own), l.covers(caaItem+"/01. First.flac"))
}

func TestAFailedDownloadIsNotRepeatedAfterAnEdit(t *testing.T) {
	t.Parallel()
	l, s := bare(t, nil), newServer(t)
	l.temporary()
	s.respond(listing, answers(503, ""))
	s.typeWith(l, []string{"import", "--metadata", otherID, "../rip"},
		"e\ny\n", appendText("[item]\ngenre = \"Jazz\""))
	assert.Equal(t, []string{listing}, s.coverRequests())
	assert.True(t, l.exists(caaItem))
}

func TestAKillWithTheArchiveNeverLeavesAnotherCover(t *testing.T) {
	t.Parallel()
	small, large := jpg(t, 300, 300, 1), jpg(t, 600, 600, 2)
	kill := func(s *server, l library, at int, args []string) bool {
		cmd := s.command(l, args...)
		cmd.Env = append(cmd.Env, "JEEVES_CRASH_AT="+strconv.Itoa(at))
		out, err := cmd.CombinedOutput()
		if err != nil {
			status := cmd.ProcessState.Sys().(syscall.WaitStatus)
			assert.Equal(t, syscall.SIGKILL, status.Signal(), "%d: %s", at, out)
		}
		return err == nil
	}

	t.Run("import", func(t *testing.T) {
		t.Parallel()
		s := newServer(t)
		s.setCover(otherID, large)
		for at := 1; ; at += stride(1) {
			l := bare(t, map[string]string{"cover.jpg": small})
			// Nothing is left of the download.
			tmp := l.temporary()
			cmd := s.command(l, caaImport...)
			cmd.Env = append(cmd.Env,
				"TMPDIR="+tmp, "JEEVES_CRASH_AT="+strconv.Itoa(at))
			out, err := cmd.CombinedOutput()
			if err != nil {
				status := cmd.ProcessState.Sys().(syscall.WaitStatus)
				assert.Equal(t,
					syscall.SIGKILL, status.Signal(), "%d: %s", at, out)
			}
			assert.Equal(t, 0, len(l.left()), "%d", at)
			if !l.exists(caaItem) {
				s.imported(l)
			}
			l.yes()
			l.assertImages(caaItem, map[string]string{"cover.jpg": large})
			if err == nil {
				assert.True(t, at > 6, "only %d crash points", at)
				break
			}
		}
	})

	t.Run("update", func(t *testing.T) {
		t.Parallel()
		s := newServer(t)
		pristine := s.embeddedOnly(t, small)
		s.setCover(otherID, large)
		for at := 1; ; at += stride(1) {
			l := pristine.copy(t)
			done := kill(s, l, at, update)
			// Unless nothing was done yet, fix goes on with the same cover.
			if l.exists(caaItem + "/cover.jpg") {
				l.yes()
			} else {
				s.run(l, update...)
			}
			l.assertImages(caaItem, map[string]string{"cover.jpg": large})
			l.assertCovers(large)
			if done {
				assert.True(t, at > 4, "only %d crash points", at)
				break
			}
		}
	})

	t.Run("switching releases", func(t *testing.T) {
		t.Parallel()
		s := newServer(t)
		s.setCover(releaseID, large)
		onlyCover := false
		pristine := s.embeddedOnly(t, small)
		for at := 1; ; at += stride(1) {
			l := pristine.copy(t)
			lock := l.read(caaItem + "/.jeeves/lock.toml")
			done := kill(s, l, at, switching)
			text, err := os.ReadFile(l.path(caaItem + "/.jeeves/lock.toml"))
			if err == nil && string(text) == lock {
				// The same command again finishes the job.
				onlyCover = onlyCover || l.exists(caaItem+"/cover.jpg")
				s.run(l, switching...)
			} else {
				l.yes()
			}
			l.assertSettled()
			assert.True(t, l.read(target+"/cover.jpg") == large, "%d", at)
			files := 0
			assert.NoError(t, filepath.WalkDir(l.path(target),
				func(path string, _ fs.DirEntry, err error) error {
					if filepath.Ext(path) == ".flac" {
						files++
						name := strings.TrimPrefix(path, l.root+"/")
						assert.Equal(t, only(large), l.covers(name), "%d", at)
					}
					return err
				}))
			assert.Equal(t, 2, files)
			if done {
				break
			}
		}
		// A short run can step over the one point that is between them.
		assert.True(t, onlyCover || testing.Short(),
			"never killed between cover and lockfile")
	})
}

// With a cover file, later updates would never ask the archive.
func TestUpdateMakesNoCoverFileWhenTheArchiveFails(t *testing.T) {
	t.Parallel()
	small, large := jpg(t, 300, 300, 1), jpg(t, 600, 600, 2)
	const again = "run `jeeves update` again to retry the download"
	for _, storage := range []bool{false, true} {
		s := newServer(t)
		l := s.embeddedOnly(t, small)
		run := func(args ...string) (string, string) {
			cmd := s.command(l, args...)
			if storage {
				// A file can't hold a temporary one, and isn't made a folder.
				cmd.Env = append(cmd.Env,
					"TMPDIR="+l.path(".jeeves/library.toml"))
			}
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			assert.NoError(t, cmd.Run(), "%s", stderr.String())
			return stdout.String(), stderr.String()
		}
		problem := outage
		if storage {
			problem = "can't store a download: "
			s.setCover(releaseID, large)
		} else {
			s.respond("release/"+releaseID, answers(503, ""))
		}

		// The metadata changes, and the pictures don't.
		out, warnings := run(switching...)
		assert.Contains(t, out, "The Band & Guest")
		assert.Contains(t, warnings, problem)
		assert.Contains(t, warnings, again)
		covers := func() [][]string {
			return [][]string{
				l.covers(target + "/1.01. First.flac"),
				l.covers(target + "/1.02. Second.flac"),
			}
		}
		assert.Equal(t, [][]string{only(small), nil}, covers())
		assert.False(t, l.exists(target+"/cover.jpg"))

		// Nothing changes while it goes on.
		before := snapshot(t, l.root)
		out, warnings = run(update...)
		assert.Equal(t, "no changes\n", out)
		assert.Contains(t, warnings, problem)
		assert.Contains(t, warnings, again)
		assert.Equal(t, before, snapshot(t, l.root))

		s.setCover(releaseID, large)
		s.run(l, update...)
		assert.True(t, l.read(target+"/cover.jpg") == large)
		assert.Equal(t, [][]string{only(large), only(large)}, covers())
		l.assertSettled()
	}
}

// What was approved is what is written, whatever happens during the review.
func TestACoverAddedDuringTheReviewStopsAnUpdate(t *testing.T) {
	t.Parallel()
	l, s := bare(t, nil), newServer(t)
	s.imported(l)
	s.setCover(otherID, jpg(t, 600, 600, 1))
	l.write("../new.jpg", jpg(t, 300, 300, 2))
	before := snapshot(t, l.root)
	s.coverRequests()
	add := "cp '" + l.path("../new.jpg") + "' '" +
		l.path(caaItem+"/cover.jpg") + "'"
	out := s.typed(l, add, "y\n", "update")
	assert.Contains(t, out, "changed since it was read")
	// Applying doesn't ask again.
	assert.Equal(t, 3, len(s.coverRequests()))
	assert.NoError(t, os.Remove(l.path(caaItem+"/cover.jpg")))
	assert.Equal(t, before, snapshot(t, l.root))
}
