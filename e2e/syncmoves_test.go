//go:build testhooks

package e2e

// Moves, removals, and what is left alone.

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// four has four albums of one artist, synced.
func four(t *testing.T, extra string) synced {
	t.Helper()
	src := newLibrary(t, music)
	for i, name := range []string{"X", "Y", "Z", "W"} {
		src.addAlbum("src/"+name, "A", name, i+1)
	}
	s := newSynced(t, src, extra)
	s.sync()
	s.encoded()
	return s
}

// rename gives an album another name in the archive.
func (s synced) rename(folder, old, name string) {
	s.t.Helper()
	s.src.edit("src/"+folder+"/.jeeves/lock.toml",
		"album = \""+old+"\"", "album = \""+name+"\"", 1)
}

// mv moves an album's folder in the archive.
func (s synced) mv(from, to string) {
	s.t.Helper()
	full := s.src.path(to)
	assert.NoError(s.t, os.MkdirAll(filepath.Dir(full), 0o755))
	assert.NoError(s.t, os.Rename(s.src.path(from), full))
}

func (s synced) remove(path string) {
	s.t.Helper()
	assert.NoError(s.t, os.RemoveAll(s.src.path(path)))
}

func TestForeignFilesStayWhereTheyAre(t *testing.T) {
	t.Parallel()
	for _, convert := range []string{"", "convert = \"mp3-v9\""} {
		s := four(t, convert)
		s.dst.write("A/X/notes.txt", "mine")
		s.rename("X", "X", "Q")
		assert.Contains(t, s.sync(), "A/X: move to A/Q, change tags of 1 file")
		assert.Equal(t, "mine", s.dst.read("A/X/notes.txt"))
		assert.Equal(t, 2, len(glob(t, s.dst, "A/[XQ]/*")))
		assert.Equal(t, 0, s.encoded())
		s.settled()

		// Only the letter case. A folder with files of others keeps it.
		s.rename("Y", "Y", "y")
		s.sync()
		assert.SliceContains(t, s.files(), "A/y/01. T2"+ext(convert))
		s.settled()
		s.dst.write("A/Z/notes.txt", "mine")
		s.rename("Z", "Z", "z")
		s.sync()
		assert.SliceContains(t, s.files(), "A/Z/01. T3"+ext(convert))
		s.settled()
		assert.Equal(t, 0, s.encoded())
	}
}

func ext(convert string) string {
	if convert == "" {
		return ".flac"
	}
	return ".mp3"
}

func glob(t *testing.T, l library, pattern string) []string {
	t.Helper()
	found, err := filepath.Glob(l.path(pattern))
	assert.NoError(t, err)
	return found
}

// swap swaps the names of two albums.
func (s synced) swap(a, b string) {
	s.t.Helper()
	s.rename(a, a, "swapping")
	s.rename(b, b, a)
	s.rename(a, "swapping", b)
}

// sameTitle gives the only tracks of albums the same title, so that their
// files have the same names.
func sameTitle(src library, folders ...string) {
	for _, folder := range folders {
		src.write("src/"+folder+"/.jeeves/overrides.toml",
			"[file.\"1-01\"]\ntitle = \"Same\"\n")
	}
}

func TestSwapsAndChains(t *testing.T) {
	t.Parallel()
	for _, convert := range []string{"", "convert = \"mp3-v9\""} {
		s := four(t, convert)
		sameTitle(s.src, "X", "Y")
		s.sync()
		s.encoded()
		x, y := s.media()["A/X/01. Same"+ext(convert)],
			s.media()["A/Y/01. Same"+ext(convert)]
		assert.True(t, x != "" && y != "")
		s.swap("X", "Y")
		// A chain into a folder that another item leaves.
		s.rename("Z", "Z", "W")
		s.rename("W", "W", "Q")
		s.sync()
		assert.Equal(t, 0, s.encoded())
		assert.Equal(t, 4, len(s.files()))
		assert.SliceContains(t, s.files(), "A/Q/01. T4"+ext(convert))
		assert.SliceContains(t, s.files(), "A/W/01. T3"+ext(convert))
		s.settled()
	}
}

func TestAnEncoderThatFailsDuringASwap(t *testing.T) {
	t.Parallel()
	s := four(t, "convert = \"mp3-v9\"")
	s.swap("X", "Y")
	// Both have to be encoded again, since their audio changed too.
	for i, name := range []string{"X", "Y"} {
		lock := "src/" + name + "/.jeeves/lock.toml"
		before := s.src.read(lock)
		s.src.distinct("src/"+name+"/t1.flac", 20+i)
		start, rest, _ := strings.Cut(before, "hash = \"")
		_, end, _ := strings.Cut(rest, "\"")
		s.src.write(lock, start+"hash = \"flac-md5:"+strings.TrimSpace(run(t,
			"metaflac", "--show-md5sum", s.src.path("src/"+name+"/t1.flac")))+
			"\""+end)
	}
	before := s.media()
	out := s.run(s.broken("lame", "exit 1"), "", "sync", "--yes")
	assert.Equal(t, 1, out.code, "%s%s", out.stdout, out.stderr)
	assert.Equal(t, before, s.media())
	s.sync()
	s.settled()
}

func TestMovesInTheSourceAreNotEncoded(t *testing.T) {
	t.Parallel()
	s := four(t, "convert = \"mp3-v9\"")
	before := s.media()
	for _, move := range [][2]string{
		{"src/X", "deep/er/X"}, {"src/Y", "t/Y"}, {"src/Z", "é/Z"},
	} {
		s.mv(move[0], move[1])
	}
	assert.Equal(t, "no changes\n", s.sync())
	assert.Equal(t, 0, s.encoded())
	assert.Equal(t, before, s.media())
	s.settled()
}

func TestDuplicatesAreNotGuessed(t *testing.T) {
	t.Parallel()
	s := four(t, "convert = \"mp3-v9\"")
	run(t, "cp", "-R", s.src.path("src/X"), s.src.path("src/dup"))
	s.src.edit("src/dup/.jeeves/lock.toml", "album = \"X\"", "album = \"C\"", 1)
	assert.Contains(t, s.sync(), "A/C: convert 1 file")
	assert.Equal(t, 1, s.encoded())
	// Which is which can't be told.
	s.mv("src/X", "x2")
	s.mv("src/dup", "dup2")
	s.sync()
	assert.Equal(t, 2, s.encoded())
	s.settled()
}

func TestRemovals(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	s.dst.write("A/X/notes.txt", "mine")
	s.dst.write("A/Y/.DS_Store", "junk")
	s.remove("src/X")
	s.remove("src/Y")
	s.rename("Z", "Z", "Q")
	out := s.sync()
	assert.HasPrefix(t, out, "A/X: remove\nA/Y: remove\n")
	assert.Contains(t, out, "removed 2 items")
	assert.Equal(t, []string{"A/Q/01. T3.flac", "A/W/01. T4.flac",
		"A/X/notes.txt"}, s.files())
	assert.False(t, s.dst.exists("A/Y"))
	s.settled()

	// Included again, it goes into the folder that is left.
	s.src.addAlbum("src/X", "A", "X", 1)
	s.sync()
	assert.SliceContains(t, s.files(), "A/X/01. T1.flac")
	s.settled()
}

func TestMoreThanHalfIsOnlyRemovedWhenAsked(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	s.remove("src/X")
	s.remove("src/Y")
	s.remove("src/Z")
	before := s.media()
	assert.Contains(t, s.fails(), "3 of 4 items would be removed")
	assert.Equal(t, before, s.media())
	out := s.run(nil, "y\n", "sync")
	assert.Equal(t, 1, out.code, "without a terminal")
	assert.Equal(t, before, s.media())
}

func TestNothingIsRemovedWhenTheSourceIsInDoubt(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	before := s.media()
	config := s.src.read(".jeeves/library.toml")

	// Not mounted.
	assert.NoError(t, os.Rename(s.src.root, s.src.root+".away"))
	s.src.root += ".away"
	assert.Contains(t, s.fails(), "isn't there")
	assert.NoError(t, os.Mkdir(s.dst.path("../library"), 0o755))
	assert.Contains(t, s.fails(), "not the root of a library")
	s.src.write(".jeeves/library.toml", "version = 1\nkind = \"books\"\n\n"+
		"[names]\npath = [\"x\"]\nfile = \"{{ title }}\"\n")
	assert.Contains(t, s.fails("--from", s.src.root), "books")
	assert.Equal(t, before, s.media())
	s.src.write(".jeeves/library.toml", config)
	s.sync("--from", s.src.root)

	// No items.
	assert.NoError(t, os.Rename(s.src.path("src"), s.src.path("../src.away")))
	assert.Contains(t, s.fails("--from", s.src.root), "has no items")
	assert.Equal(t, before, s.media())
	assert.NoError(t, os.Rename(s.src.path("../src.away"), s.src.path("src")))

	// A folder that can't be read.
	s.src.addAlbum("other/N", "A", "N", 9)
	s.sync("--from", s.src.root)
	assert.NoError(t, os.Chmod(s.src.path("src"), 0o000))
	t.Cleanup(func() { _ = os.Chmod(s.src.path("src"), 0o755) })
	out := s.jeeves("sync", "--yes", "--from", s.src.root)
	assert.Contains(t, out.stderr, "nothing is removed")
	assert.SliceContains(t, s.files(), "A/X/01. T1.flac")
	assert.NoError(t, os.Chmod(s.src.path("src"), 0o755))
}

func TestIncludeAndExclude(t *testing.T) {
	t.Parallel()
	src := archive(t)
	src.addAlbum("A/Z", "A", "Z", 4)
	s := newSynced(t, src,
		"[sync]\ninclude = [\"A\", \"B\", \"Nope\"]\nexclude = [\"A/Z\"]")
	out := s.jeeves("sync", "--yes")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Contains(t, out.stderr, "matches no item in the library synced from: Nope")
	assert.Equal(t, []string{
		"A/X/01. T1.flac", "A/X/02. T2.flac", "B/Y/01. T3.flac"}, s.files())
	s.dst.edit(".jeeves/library.toml", "exclude = [\"A/Z\"]", "exclude = []", 1)
	s.dst.edit(".jeeves/library.toml", "\"A\", \"B\", \"Nope\"", "\"A/Z\", \"B\"", 1)
	got := s.sync()
	assert.Contains(t, got, "A/X: remove")
	assert.Equal(t, []string{"A/Z/01. T4.flac", "B/Y/01. T3.flac"}, s.files())
}

func TestForeignFilesAreNeverChanged(t *testing.T) {
	t.Parallel()
	src := archive(t)
	s := newSynced(t, src, "")
	s.dst.write("A/X/01. T1.flac", "mine")
	s.dst.write("B/Y", "a file")
	out := s.jeeves("sync", "--yes")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "in the way")
	assert.Equal(t, "mine", s.dst.read("A/X/01. T1.flac"))
	assert.Equal(t, "a file", s.dst.read("B/Y"))
}

func TestChangedCopiesAreErrors(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	// Other audio in the place of one that sync made.
	s.dst.flac("A/X/01. T1.flac", 70, nil)
	s.rename("X", "X", "Q")
	changed := s.dst.read("A/X/01. T1.flac")
	assert.Contains(t, s.fails(), "was changed by something else")
	assert.Equal(t, changed, s.dst.read("A/X/01. T1.flac"))
	s.remove("src/X")
	assert.Contains(t, s.fails(), "was changed by something else")
	assert.Equal(t, changed, s.dst.read("A/X/01. T1.flac"))

	// Edited tags are undone.
	run(t, "metaflac", "--set-tag=GENRE=Noise", s.dst.path("A/Y/01. T2.flac"))
	assert.NoError(t, os.RemoveAll(s.dst.path("A/X")))
	assert.Contains(t, s.sync(), "A/Y: change tags of 1 file")
	assert.NotContains(t, strings.Join(s.dst.tags("A/Y/01. T2.flac"), " "), "GENRE")

	// A deleted one is made again, and a touched one only noted.
	assert.NoError(t, os.Remove(s.dst.path("A/Y/01. T2.flac")))
	assert.Contains(t, s.sync(), "A/Y: copy 1 file")
	run(t, "touch", "-t", "200001010000", s.dst.path("A/Y/01. T2.flac"))
	assert.Equal(t, "no changes\n", s.sync())
	s.settled()
}

func TestAnErrorLeavesTheOthersAndTheCopy(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	s.rename("X", "X", "Q")
	s.rename("Y", "Y", "R")
	assert.NoError(t, os.Remove(s.src.path("src/X/t1.flac")))
	out := s.jeeves("sync", "--yes")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "missing")
	assert.SliceContains(t, s.files(), "A/X/01. T1.flac")
	assert.SliceContains(t, s.files(), "A/R/01. T2.flac")

	// Two that need the same folder.
	s.src.distinct("src/X/t1.flac", 1)
	s.rename("X", "Q", "Z")
	err := s.fails()
	assert.Contains(t, err, "needs the same folder")
	assert.SliceContains(t, s.files(), "A/X/01. T1.flac")
	assert.SliceContains(t, s.files(), "A/Z/01. T3.flac")
}

func TestAManifestThatCantBeReadIsNeverRemoved(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	s.dst.write(".jeeves/manifest/1.toml", "nonsense")
	out := s.jeeves("sync", "--yes")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "1.toml")
	assert.Contains(t, out.stderr, "in the way")
	assert.Equal(t, 4, len(s.files()))
}

// layout gives the synced library another template for its folders.
func (s synced) layout(path string) {
	s.t.Helper()
	text := s.dst.read(".jeeves/library.toml")
	start, rest, _ := strings.Cut(text, "path = [")
	_, end, _ := strings.Cut(rest, "\nfile = ")
	s.dst.write(".jeeves/library.toml",
		start+"path = ["+path+"]\nfile = "+end)
}

func TestMovesBelowAndAboveItsOwnFolder(t *testing.T) {
	t.Parallel()
	s := four(t, "convert = \"mp3-v9\"")
	s.dst.write("A/X/notes.txt", "mine")
	s.layout(`"{{ albumartist }}", "{{ album }}", "in"`)
	s.sync()
	assert.Equal(t, []string{"A/W/in/01. T4.mp3", "A/X/in/01. T1.mp3",
		"A/X/notes.txt", "A/Y/in/01. T2.mp3", "A/Z/in/01. T3.mp3"}, s.files())
	s.settled()
	s.layout(`"{{ albumartist }}", "{{ album }}"`)
	s.sync()
	assert.Equal(t, []string{"A/W/01. T4.mp3", "A/X/01. T1.mp3",
		"A/X/notes.txt", "A/Y/01. T2.mp3", "A/Z/01. T3.mp3"}, s.files())
	s.settled()
	assert.Equal(t, 0, s.encoded())
}

func TestFoldersThatDifferInCase(t *testing.T) {
	t.Parallel()
	src := newLibrary(t, music)
	src.addAlbum("x", "Bb", "X", 1)
	src.addAlbum("y", "BB", "Y", 2)
	s := newSynced(t, src, "")
	s.sync()
	s.settled()
}

func TestASourceThatChangesAfterTheReview(t *testing.T) {
	t.Parallel()
	s := newSynced(t, archive(t), "")
	// The source isn't the same afterwards, so this goes around the check.
	out := s.dst.jeeves("sync", "--yes")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	s.src.write("A/X/.jeeves/overrides.toml", "[item]\ngenre = \"Jazz\"\n")
	s.src.write("B/Y/.jeeves/overrides.toml", "[item]\ngenre = \"Jazz\"\n")
	out = s.dst.run(t, "JEEVES_RUN_AT=made:echo >> \"$1\"", "sync", "--yes")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "changed since it was read")
	assert.SliceContains(t, s.files(), "A/X/01. T1.flac")
}

// run runs a command with something set in the environment.
func (l library) run(t *testing.T, env string, args ...string) output {
	t.Helper()
	cmd := jeevesCommand(args...)
	cmd.Dir = l.root
	cmd.Env = append(os.Environ(), env)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return output{cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()}
}

func TestAnItemWithoutALockfileKeepsItsCopy(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	assert.NoError(t, os.Remove(s.src.path("src/X/.jeeves/lock.toml")))
	out := s.jeeves("sync", "--yes")
	assert.Contains(t, out.stderr, "has no lock.toml")
	assert.Equal(t, 4, len(s.files()), "%s", out.stdout)
}
