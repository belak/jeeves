//go:build testhooks

package music_test

// Syncing to a library of MP3s with covers for simple players.

import (
	"bytes"
	"errors"
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	"go.senan.xyz/taglib"

	"github.com/belak/jeeves/internal/core"
)

// converting makes a synced library beside l, which converts to MP3.
func (l library) converting(settings string) library {
	l.t.Helper()
	dst := library{l.t, filepath.Join(filepath.Dir(l.root), "synced"), l.kind}
	assert.NoError(l.t, os.Mkdir(dst.root, 0o755))
	_, _, err := core.InitFrom(dst.root, l.root,
		map[string]core.Kind{"music": l.kind})
	assert.NoError(l.t, err)
	dst.write(".jeeves/library.toml", strings.Replace(
		dst.read(".jeeves/library.toml"), "[names]",
		"convert = \"mp3-v9\"\n[sync]\n"+settings+"\n[names]", 1))
	return dst
}

// sync brings a synced library up to date with from, and returns what it
// reviewed and everything that went wrong.
func (l library) sync(from library) (string, error) {
	l.t.Helper()
	plan, err := l.open().PlanSync(from.root,
		map[string]core.Kind{"music": from.kind})
	if err != nil {
		return "", err
	}
	defer plan.Close()
	// As the command does before it asks.
	if err := plan.Ready(); err != nil {
		return "", err
	}
	review := plan.Review(false)
	problems := plan.Errors
	_, _, err = plan.Run(func(err error) { problems = append(problems, err) })
	return review, errors.Join(append(problems, err)...)
}

// side is the width of an image.
func side(t *testing.T, data []byte) int {
	t.Helper()
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	assert.NoError(t, err)
	return config.Width
}

func TestSyncedCovers(t *testing.T) {
	t.Parallel()
	l := duo(t)
	l.write(item+"/cover.jpg", jpg(800, 800, 1))
	l.fix()
	dst := l.converting("cover_size = 300\ncover_file = true")
	synced := []string{item + "/01. T1.mp3", twoMP3}
	_, err := dst.sync(l)
	assert.NoError(t, err)
	assert.Equal(t, 300, side(t, []byte(dst.read(item+"/cover.jpg"))))
	for _, path := range synced {
		embedded, err := taglib.ReadImage(dst.path(path))
		assert.NoError(t, err)
		assert.Equal(t, 300, side(t, embedded), "%s", path)
	}
	review, err := dst.sync(l)
	assert.NoError(t, err)
	assert.Equal(t, "", review)

	// Without cover_file, the cover.jpg goes.
	dst.write(".jeeves/library.toml", strings.Replace(
		dst.read(".jeeves/library.toml"), "\ncover_file = true\n", "\n", 1))
	_, err = dst.sync(l)
	assert.NoError(t, err)
	assert.Equal(t, nil, dst.jpegs(item))
}

// jpegs are the JPEGs in a folder of the library.
func (l library) jpegs(folder string) []string {
	l.t.Helper()
	var out []string
	for name := range l.files(folder) {
		if filepath.Ext(name) == ".jpg" {
			out = append(out, name)
		}
	}
	return out
}

func TestSyncingWhatCannotBeConverted(t *testing.T) {
	l := newLibrary(t)
	surround := cd.With(func(s *sound) { s.Channels = 6 })
	l.album(encoded(t, "flac", surround, 1))
	l.fix()
	_, err := l.converting("").sync(l)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "MP3")

	// An encoder that fails or is missing leaves nothing behind.
	l = newLibrary(t)
	l.album(flac(t, 1))
	l.fix()
	for name, c := range map[string]struct{ commands, want string }{
		"lame failing": {"echo boom >&2; exit 1", "boom"},
		"lame missing": {"", "converting needs lame"},
	} {
		t.Run(name, func(t *testing.T) {
			dst := library{t, l.root, l.kind}.converting("")
			replace(t, "lame", c.commands)
			_, err := dst.sync(l)
			assert.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
			for path := range dst.files(".") {
				assert.HasPrefix(t, path, ".jeeves/")
			}
			assert.NoError(t, os.RemoveAll(dst.root))
		})
	}
}

// reissue is a source that also has a second release, with another title for
// the second track, and a first one that is much longer.
type reissue struct{ source }

const reissued = "musicbrainz:99999999-2222-3333-4444-555555555555"

func (r reissue) Fetch(id string) (core.Entry, error) {
	entry, err := r.source.Fetch(id)
	if err == nil && id == reissued {
		entry.Parts[0].Length = time.Minute
		entry.Parts[1].Fields["title"] = core.Text("Other")
	}
	return entry, err
}

func TestUpdatingToAnotherRelease(t *testing.T) {
	t.Parallel()
	l := rip(t)
	asked := 0
	l.kind = reissue{source{asked: &asked}}
	l.imports(choice{source: true})

	opened := l.open()
	update, err := opened.Update(item, reissued)
	assert.NoError(t, err)
	assert.Equal(t, 1, len(update.Lengths), "%v", update.Lengths)
	_, err = opened.Apply(update.Plan)
	assert.NoError(t, err)
	l.assertSettled()
	l.read(item + "/02. Other.flac")
	assert.Contains(t, l.read(item+"/.jeeves/lock.toml"), reissued)
}
