//go:build testhooks

package e2e

// A synced library as the source of another: library -> ipod -> dap.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
	"golang.org/x/sys/unix"
)

// chain has an archive, the ipod synced from it, and the dap synced from that.
func chain(t *testing.T, middle, device string) (s, dap synced) {
	t.Helper()
	src := newLibrary(t, music)
	src.addAlbum("src/X", "A", "X", 1, 2)
	src.addAlbum("src/Y", "A", "Y", 3)
	s = newSynced(t, src, middle)
	s.sync()
	dap = newSyncedAs(t, s.dst, "dap", device)
	return s, dap
}

// follow syncs the device, which has to be the same as a new one afterwards,
// with nothing left to do. It returns the output.
func follow(dap synced) string {
	dap.t.Helper()
	out := dap.sync()
	dap.settled()
	dap.sameAsNew()
	return out
}

func TestADeviceIsTheSameAsOneSyncedDirectly(t *testing.T) {
	t.Parallel()
	for _, c := range [][2]string{
		{"convert = \"mp3-v9\"\n[sync]\ncover_file = true",
			"convert = \"mp3-v9\"\n[sync]\ncover_file = true"},
		{"", "convert = \"mp3-v9\"\n[sync]\ncover_size = 40"},
		{"[sync]\ncover_size = 40", "[sync]\ncover_size = 40\ncover_file = true"},
	} {
		src := newLibrary(t, music)
		src.addAlbum("src/X", "A", "X", 1, 2)
		src.addAlbum("src/Y", "A", "Y", 3)
		src.write("src/X/cover.jpg", jpg(t, 80, 60, 1))
		src.write("src/X/.jeeves/overrides.toml", "[item]\ngenre = \"Jazz\"\n"+
			"[names]\nalbum = \"Short\"\n[file.\"1-02\".names]\ntitle = \"Two\"\n")
		s := newSynced(t, src, c[0])
		s.sync()
		dap := newSyncedAs(t, s.dst, "dap", c[1])
		dap.dst.edit(".jeeves/library.toml", ". {{ title }}", " {{ title }}", 1)
		follow(dap)
		direct := newSyncedAs(t, src, "direct", c[1])
		direct.dst.edit(".jeeves/library.toml", ". {{ title }}", " {{ title }}", 1)
		direct.sync()
		assert.Equal(t, direct.files(), dap.files(), "%v", c)
		assert.SliceContains(t, dap.files(), ext2("A/Short/02 Two", dap), "%v", c)
		assert.Equal(t, direct.fields(), dap.fields(), "%v", c)
	}
}

// ext2 is a path with the extension that the library's media have.
func ext2(path string, s synced) string {
	if strings.Contains(s.dst.read(".jeeves/library.toml"), "\nconvert") {
		return path + ".mp3"
	}
	return path + ".flac"
}

// fields are the values in the manifests, apart from what tells which audio is
// meant.
func (s synced) fields() []string {
	s.t.Helper()
	var out []string
	for _, record := range s.records() {
		var lines []string
		for line := range strings.SplitSeq(record, "\n") {
			if !strings.HasPrefix(line, "source = ") &&
				!strings.HasPrefix(line, "source_fingerprint = ") &&
				!strings.HasPrefix(line, "fingerprint = ") &&
				!strings.HasPrefix(line, "hash = ") &&
				!strings.HasPrefix(line, "size = ") &&
				!strings.HasPrefix(line, "made = ") {
				lines = append(lines, line)
			}
		}
		out = append(out, strings.Join(lines, "\n"))
	}
	return out
}

func TestAMiddleLibraryThatIsBeingSynced(t *testing.T) {
	t.Parallel()
	s, dap := chain(t, "", "")
	dap.sync()
	lock, err := os.Open(s.dst.path(".jeeves"))
	assert.NoError(t, err)
	defer lock.Close()
	assert.NoError(t, unix.Flock(int(lock.Fd()), unix.LOCK_EX))
	before := stamped(t, dap.dst.root)
	for _, command := range []string{"sync", "status"} {
		out := dap.jeeves(command)
		assert.Equal(t, 1, out.code, "%s", out.stdout)
		assert.Contains(t, out.stderr, "another run of jeeves is working on it")
	}
	assert.Equal(t, before, stamped(t, dap.dst.root))
	// Others can read it at the same time.
	assert.NoError(t, unix.Flock(int(lock.Fd()), unix.LOCK_SH))
	assert.Equal(t, "no changes\n", dap.sync())
	assert.NoError(t, unix.Flock(int(lock.Fd()), unix.LOCK_UN))

	// Nor can it be synced while something is made from it.
	s.src.write("src/Y/.jeeves/overrides.toml", "[item]\ngenre = \"Jazz\"\n")
	s.sync()
	// A sync there would want the lock alone, and wait for it in vain.
	out := dap.run([]string{"JEEVES_RUN_AT=approved:python3 -c 'import " +
		"fcntl,os,sys; fcntl.flock(os.open(sys.argv[1], os.O_RDONLY), " +
		"fcntl.LOCK_EX|fcntl.LOCK_NB)' '" + s.dst.path(".jeeves") + "' 2>'" +
		dap.dst.path("../err") + "'; true"}, "", "sync", "--yes")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Contains(t, dap.dst.read("../err"), "BlockingIOError")
}

// Pictures that stay in files are read from the middle one, which also has to
// hold what its manifest says.
func TestPicturesPassDown(t *testing.T) {
	t.Parallel()
	src := newLibrary(t, music)
	src.addAlbum("src/Back", "A", "Back", 1)
	src.addAlbum("src/Own", "A", "Own", 2, 3)
	src.write("src/Own/.jeeves/overrides.toml", "[normalize]\nart = \"track\"\n")
	picture := func(kind, file string, seed int) {
		src.write("p.jpg", jpg(t, 50, 50, seed))
		run(t, "metaflac", "--import-picture-from="+kind+"|image/jpeg|||"+
			src.path("p.jpg"), src.path(file))
		assert.NoError(t, os.Remove(src.path("p.jpg")))
	}
	picture("4", "src/Back/t1.flac", 1)
	picture("3", "src/Own/t1.flac", 2)
	picture("3", "src/Own/t2.flac", 3)
	for i, convert := range []string{"", "convert = \"mp3-v9\"\n"} {
		s := newSyncedAs(t, src, "ipod"+strconv.Itoa(i),
			"[sync]\ncover_size = 45")
		s.sync()
		dap := newSyncedAs(t, s.dst, filepath.Base(s.dst.root)+"-dap",
			convert+"[sync]\ncover_size = 30")
		follow(dap)

		// A picture that isn't the recorded one.
		track := s.dst.path("A/Back/01. T1.flac")
		run(t, "metaflac", "--remove", "--block-type=PICTURE", track)
		assert.NoError(t, os.RemoveAll(dap.dst.path("A/Back")))
		assert.Contains(t, dap.fails(), "changed: 01. T1.flac")
	}
}

// Without locks, a sync of the middle one can start during the review.
func TestAMiddleLibraryThatStartsSyncingDuringTheReview(t *testing.T) {
	t.Parallel()
	s, dap := chain(t, "", "")
	dap.sync()
	s.remove("src/X")
	s.sync()
	before := dap.media()
	// Not through run, which would see the middle one change.
	cmd := jeevesCommand("sync", "--yes")
	cmd.Dir = dap.dst.root
	cmd.Env = append(os.Environ(), "JEEVES_FAT="+s.dst.root,
		"JEEVES_RUN_AT=approved:touch '"+s.dst.path(".jeeves/syncing")+"'")
	out, err := cmd.CombinedOutput()
	assert.Error(t, err, "%s", out)
	assert.Contains(t, string(out), "changed since it was read")
	assert.Equal(t, before, dap.media())
}

func TestAPictureChangedByHandInTheMiddle(t *testing.T) {
	t.Parallel()
	for _, track := range []string{"01. T1.flac", "02. T2.flac"} {
		src := newLibrary(t, music)
		src.addAlbum("src/X", "A", "X", 1, 2)
		src.write("src/X/cover.jpg", jpg(t, 80, 60, 1))
		s := newSynced(t, src, "")
		s.sync()
		dap := newSyncedAs(t, s.dst, "dap", "[sync]\ncover_size = 21")
		path := s.dst.path("A/X/" + track)
		s.dst.write("../p.jpg", jpg(t, 33, 33, 9))
		run(t, "metaflac", "--remove", "--block-type=PICTURE", path)
		run(t, "metaflac", "--import-picture-from="+s.dst.path("../p.jpg"), path)
		errors := dap.fails()
		assert.Contains(t, errors, "changed: "+track)
		assert.Contains(t, errors, "run `jeeves sync` there first")
		s.sync()
		follow(dap)
	}
}
