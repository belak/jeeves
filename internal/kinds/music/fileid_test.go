//go:build testhooks

package music_test

// The IDs that files hold, from import to a synced library of MP3s.

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
	"go.senan.xyz/taglib"

	"github.com/belak/jeeves/internal/audiotest"
)

const idTag = "JEEVES_ID"

var (
	idLine = regexp.MustCompile(`(?m)^id = .*\n`)
	uuid   = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
)

// id returns the ID that a file holds.
func (l library) id(path string) string {
	l.t.Helper()
	values := l.tags(path)[idTag]
	assert.Equal(l.t, 1, len(values), "%s: %v", path, values)
	assert.True(l.t, uuid.MatchString(values[0]), "%s: %v", path, values)
	return values[0]
}

// retag replaces the tags of a file, and keeps its pictures and audio.
func (l library) retag(path string, tags map[string][]string) {
	l.t.Helper()
	assert.NoError(l.t, taglib.WriteTags(l.path(path), tags, taglib.Clear))
	// TagLib also adds an ID3v1 tag to an MP3.
	content := l.read(path)
	if at := len(content) - 128; strings.HasPrefix(content[at:], "TAG") {
		l.write(path, content[:at])
	}
}

// identify gives a file this ID, or none.
func (l library) identify(path, id string) {
	l.t.Helper()
	tags := l.tags(path)
	delete(tags, idTag)
	if id != "" {
		tags[idTag] = []string{id}
	}
	l.retag(path, tags)
}

// edit replaces a file's audio, as an editor that keeps the tags does.
func (l library) edit(path, content string) {
	l.t.Helper()
	tags := l.tags(path)
	l.write(path, content)
	l.retag(path, tags)
}

func (l library) audio(path string) string {
	l.t.Helper()
	_, audio := split(l.read(path))
	return audio
}

func (l library) lock() string {
	l.t.Helper()
	return l.read(item + "/.jeeves/lock.toml")
}

// oldDuo is duo as it was before files had IDs.
func oldDuo(t *testing.T) library {
	t.Helper()
	l := duo(t)
	l.write(item+"/.jeeves/lock.toml", idLine.ReplaceAllString(l.lock(), ""))
	l.identify(oneFLAC, "")
	l.identify(twoMP3, "")
	return l
}

// It can't be parallel, since it replaces a program.
func TestAnExistingLibraryGetsIDsWithoutEncoding(t *testing.T) {
	l := oldDuo(t)
	before := map[string]map[string][]string{}
	audio := map[string]string{}
	for _, path := range []string{oneFLAC, twoMP3} {
		before[path], audio[path] = l.tags(path), l.audio(path)
	}
	// Measuring decodes.
	real, err := exec.LookPath("flac")
	assert.NoError(t, err)
	replace(t, "flac", `case "$*" in *--decode*|*--test*) exec `+real+
		` "$@";; esac; echo encoding >&2; exit 1`)

	assert.Equal(t, item+"\n  1-01, 1-02 id:\n    + added\n\n2 changes\n",
		l.review())
	l.fix()
	assert.NotEqual(t, l.id(oneFLAC), l.id(twoMP3))
	for path, tags := range before {
		assert.Contains(t, l.lock(), "id = '"+l.id(path)+"'")
		tags[idTag] = []string{l.id(path)}
		assert.Equal(t, tags, l.tags(path))
		assert.True(t, l.audio(path) == audio[path], "%s", path)
	}
}

// Other programs look for the tags by these names.
func TestHowIDsAreStored(t *testing.T) {
	t.Parallel()
	l := duo(t)
	assert.Equal(t, idTag+"="+l.id(oneFLAC)+"\n",
		program(t, "metaflac", "--show-tag="+idTag, l.path(oneFLAC)))
	text := "\x03" + idTag + "\x00" + l.id(twoMP3)
	assert.Contains(t, l.read(twoMP3),
		audiotest.Frame("TXXX", 4, len(text), "\x00\x00", text))
}

func TestALostIDIsRestored(t *testing.T) {
	t.Parallel()
	for _, other := range []string{"", "someone-else"} {
		l := duo(t)
		for _, path := range []string{oneFLAC, twoMP3} {
			want := l.id(path)
			l.identify(path, other)
			l.fix()
			assert.Equal(t, want, l.id(path))
		}
	}
}

func TestEditedAudioIsKnownByItsID(t *testing.T) {
	t.Parallel()
	for path, edited := range map[string]string{
		oneFLAC: encoded(t, "flac", cd, 3), twoMP3: mp3(t, 3),
		// Without an MD5, all of it is decoded.
		oneFLAC + " without an MD5": withoutMD5(encoded(t, "flac", cd, 3)),
	} {
		path, _, _ := strings.Cut(path, " without")
		l := duo(t)
		id, gains := l.id(path), l.gains(path)
		l.edit(path, edited)
		audio := l.audio(path)
		assert.Contains(t, l.review(), "content:\n    + edited outside jeeves\n")
		l.fix()
		assert.Equal(t, id, l.id(path))
		assert.True(t, l.audio(path) == audio, "%s", path)
		assert.NotEqual(t, gains, l.gains(path), "%s is measured again", path)

		// Without its ID, it could be any file.
		other := flac(t, 4)
		if path == twoMP3 {
			other = mp3(t, 4)
		}
		l.write(path, other)
		l.assertRefused("content doesn't match the lockfile")
	}
}

func TestSwappedTracksAreRefused(t *testing.T) {
	t.Parallel()
	for name, contents := range map[string][]string{
		"FLAC": {flac(t, 1), flac(t, 2)}, "MP3": {mp3(t, 1), mp3(t, 2)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLibrary(t)
			l.album(contents...)
			l.fix()
			ext := "." + strings.ToLower(name)
			one, two := item+"/01. T1"+ext, item+"/02. T2"+ext
			first, second := l.read(one), l.read(two)
			l.write(one, second)
			l.write(two, first)
			l.assertRefused("content doesn't match the lockfile")
		})
	}
}

func TestEveryImportedFileGetsAnID(t *testing.T) {
	t.Parallel()
	l := newLibrary(t)
	for i, file := range []struct{ ext, content string }{
		{"flac", flac(t, 1)}, {"mp3", mp3(t, 2)},
		{"wav", encoded(t, "wav", cd, 3)}, {"aiff", encoded(t, "aiff", cd, 4)},
	} {
		path := "../rip/" + string(rune('1'+i)) + "." + file.ext
		l.write(path, file.content)
		name(t, l.path(path), i+1)
		// As if all were from another library.
		tags := l.tags(path)
		tags[idTag] = []string{"foreign"}
		assert.NoError(t, taglib.WriteTags(l.path(path), tags, taglib.Clear))
		assert.Equal(t, []string{"foreign"}, l.tags(path)[idTag], "%s", path)
	}
	assert.NotContains(t, l.imports(choice{}).review, "id:")
	seen := map[string]bool{}
	for _, path := range []string{
		imported(1), item + "/02. T2.mp3", imported(3), imported(4),
	} {
		seen[l.id(path)] = true
		assert.Contains(t, l.lock(), "id = '"+l.id(path)+"'")
	}
	assert.Equal(t, 4, len(seen))

	// A copy of one is refused, also once its audio was edited.
	l.remove("../rip")
	l.write("../rip/1.flac", l.read(imported(3)))
	l.edit("../rip/1.flac", flac(t, 9))
	l.refusesImport(choice{}, "already in the library: "+imported(3))
}

func TestUpdatingKeepsIDs(t *testing.T) {
	t.Parallel()
	l := rip(t)
	asked := 0
	l.kind = reissue{source{asked: &asked}}
	l.imports(choice{source: true})
	one, two := l.id(imported(1)), l.id(imported(2))
	opened := l.open()
	update, err := opened.Update(item, reissued)
	assert.NoError(t, err)
	_, err = opened.Apply(update.Plan)
	assert.NoError(t, err)
	l.assertSettled()
	assert.Equal(t, one, l.id(imported(1)))
	assert.Equal(t, two, l.id(item+"/02. Other.flac"))
}

// It can't be parallel, since it replaces a program.
func TestSyncedMP3sGetIDsWithoutEncoding(t *testing.T) {
	l := oldDuo(t)
	dst := l.converting("")
	source := l.files(".")
	_, err := dst.sync(l)
	assert.NoError(t, err)
	assertSame(t, source, l.files("."))
	files := map[string]string{item + "/01. T1.mp3": oneFLAC, twoMP3: twoMP3}
	audio := map[string]string{}
	for path := range files {
		assert.Zero(t, dst.tags(path)[idTag], "the source has none")
		audio[path] = dst.audio(path)
	}

	l.fix()
	path := os.Getenv("PATH")
	replace(t, "lame", "echo encoding >&2; exit 1")
	review, err := dst.sync(l)
	assert.NoError(t, err)
	assert.Contains(t, review, "change tags of 2 files")
	for path, from := range files {
		assert.Equal(t, l.id(from), dst.id(path))
		assert.True(t, dst.audio(path) == audio[path], "%s", path)
	}
	review, err = dst.sync(l)
	assert.NoError(t, err)
	assert.Equal(t, "", review)

	// Edited audio is converted again, and a copy edited here is replaced.
	t.Setenv("PATH", path)
	l.edit(oneFLAC, encoded(t, "flac", cd, 3))
	l.fix()
	dst.edit(twoMP3, mp3(t, 5))
	review, err = dst.sync(l)
	assert.NoError(t, err)
	assert.Contains(t, review, "convert 1 file to mp3-v9")
	assert.Contains(t, review, "replace 1 file edited here")
	assert.True(t, dst.audio(item+"/01. T1.mp3") != audio[item+"/01. T1.mp3"])
	assert.True(t, dst.audio(twoMP3) == audio[twoMP3])
	for path, from := range files {
		assert.Equal(t, l.id(from), dst.id(path))
	}
}
