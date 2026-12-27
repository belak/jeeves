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

func TestChangesPassDown(t *testing.T) {
	t.Parallel()
	s, dap := chain(t, "convert = \"mp3-v9\"", "[sync]\ncover_file = true")
	follow(dap)
	step := func(change func(), want ...string) {
		t.Helper()
		change()
		// Nothing gets here before it is in the middle one.
		assert.Equal(t, "no changes\n", dap.sync())
		s.sync()
		out := follow(dap)
		if len(want) == 0 {
			assert.Equal(t, "no changes\n", out)
		}
		for _, line := range want {
			assert.Contains(t, out, line)
		}
		assert.Equal(t, 0, dap.encoded())
	}
	step(func() {
		s.src.write("src/X/.jeeves/overrides.toml", "[item]\ngenre = \"Jazz\"\n")
	}, "A/X: change tags of 2 files")
	// The archive's folder alone changes nothing further down.
	step(func() { s.mv("src/X", "src/deep/X") })
	step(func() { s.rename("deep/X", "X", "Z") },
		"A/X: move to A/Z, change tags of 2 files")
	step(func() {
		s.src.edit("src/deep/X/.jeeves/lock.toml", "\"T2\"", "\"T9\"", 1)
	}, "A/Z: change tags of 1 file, rename 1 file")
	step(func() {
		lock := "src/Y/.jeeves/lock.toml"
		start, rest, _ := strings.Cut(s.src.read(lock), "hash = \"")
		_, end, _ := strings.Cut(rest, "\"")
		s.src.write(lock, start+"hash = \"flac-md5:"+
			s.src.distinct("src/Y/t1.flac", 30)+"\""+end)
	}, "A/Y: copy 1 file")
	step(func() { s.src.write("src/Y/cover.jpg", jpg(t, 80, 80, 3)) },
		"A/Y: change tags of 1 file, add cover.jpg")
	step(func() { s.src.write("src/Y/cover.jpg", jpg(t, 90, 90, 4)) },
		"A/Y: change tags of 1 file, replace cover.jpg")
	step(func() { s.src.addAlbum("src/w", "A", "W", 6) }, "A/W: copy 1 file")
	step(func() { s.remove("src/w") }, "A/W: remove")
	// Folders that swap in the middle one are other audio to the device.
	s.swap2("deep/X", "Z", "Y", "Y")
	s.sync()
	assert.Contains(t, follow(dap), "A/Y: copy 2 files")
}

// swap2 swaps the names of two albums in different folders.
func (s synced) swap2(a, first, b, second string) {
	s.t.Helper()
	s.rename(a, first, "swapping")
	s.rename(b, second, first)
	s.rename(a, "swapping", second)
}

// A chain of three, whose middle one starts to convert.
func TestAChainOfThreeAndCopiesConvertedLater(t *testing.T) {
	t.Parallel()
	s, dap := chain(t, "", "convert = \"mp3-v9\"")
	follow(dap)
	assert.Equal(t, []string{
		"A/X/01. T1.mp3", "A/X/02. T2.mp3", "A/Y/01. T3.mp3",
	}, dap.files())
	last := newSyncedAs(t, dap.dst, "last", "")
	follow(last)
	assert.Equal(t, dap.media(), last.media())
	assert.Equal(t, 0, last.encoded())

	// The middle one makes the same from now on, which is copied.
	s.dst.edit(".jeeves/library.toml", "[names]", "convert = \"mp3-v9\"\n[names]", 1)
	s.sync()
	assert.Contains(t, follow(dap), "A/X: copy 2 files")
	assert.Equal(t, 0, dap.encoded())
	follow(last)
}

func TestIncludeAndExcludeNameTheMiddleOnesFolders(t *testing.T) {
	t.Parallel()
	_, dap := chain(t, "", "[sync]\nexclude = [\"A/X\"]")
	follow(dap)
	assert.Equal(t, []string{"A/Y/01. T3.flac"}, dap.files())
}

func TestAMiddleLibraryThatWasChanged(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(track string){
		"missing": func(track string) { assert.NoError(t, os.Remove(track)) },
		"changed": func(track string) {
			assert.NoError(t, os.WriteFile(track, []byte("x"), 0o644))
		},
		"moved": func(track string) {
			folder := filepath.Dir(track)
			assert.NoError(t, os.Rename(folder, folder+"2"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, dap := chain(t, "[sync]\ncover_file = true", "")
			dap.sync()
			before := dap.media()
			// Others go on.
			s.src.write("src/Y/.jeeves/overrides.toml",
				"[item]\ngenre = \"Jazz\"\n")
			s.sync()
			change(s.dst.path("A/X/01. T1.flac"))
			out := dap.jeeves("sync", "--yes")
			assert.Equal(t, 1, out.code, "%s", out.stdout)
			assert.Contains(t, out.stderr, "error: A/X: isn't as it was synced")
			assert.Contains(t, out.stderr, "run `jeeves sync` there first")
			assert.Contains(t, out.stderr, "01. T1.flac")
			assert.Equal(t, before["A/X/01. T1.flac"], dap.dst.read("A/X/01. T1.flac"))
			status := dap.jeeves("status")
			assert.Equal(t, 1, status.code)
			assert.Contains(t, status.stderr, "error: A/X: isn't as it was synced")
		})
	}
}

// A time alone isn't a change.
func TestTouchedFilesInTheMiddle(t *testing.T) {
	t.Parallel()
	s, dap := chain(t, "[sync]\ncover_file = true", "")
	dap.sync()
	assert.NoError(t, unix.Utimes(s.dst.path("A/X/01. T1.flac"),
		[]unix.Timeval{{Sec: 1e9}, {Sec: 1e9}}))
	assert.Equal(t, "no changes\n", dap.sync())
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

// Albums can be missing from one whose last sync didn't finish.
func TestAnInterruptedMiddleLibrary(t *testing.T) {
	t.Parallel()
	s, dap := chain(t, "", "")
	dap.sync()
	s.remove("src/X")
	s.src.write("src/Y/.jeeves/overrides.toml", "[item]\ngenre = \"Jazz\"\n")
	s.sync()
	s.dst.write(".jeeves/syncing", "")
	out := dap.jeeves("sync", "--yes")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Contains(t, out.stderr, "warning: nothing is removed")
	assert.Contains(t, out.stderr, "didn't finish")
	assert.Contains(t, out.stdout, "A/Y: change tags of 1 file")
	assert.NotContains(t, out.stdout, "remove")
	assert.Equal(t, 3, len(dap.files()))

	// Nor files of an item.
	s.dst.write(".jeeves/syncing", "")
	lock := "src/Y/.jeeves/lock.toml"
	s.src.addAlbum("src/Y", "A", "Y", 3, 4)
	s.sync()
	dap.sync()
	s.src.write(lock, strings.Split(s.src.read(lock), "\n[file.\"1-02\"]")[0])
	assert.NoError(t, os.Remove(s.src.path("src/Y/t2.flac")))
	s.sync()
	s.dst.write(".jeeves/syncing", "")
	out = dap.jeeves("sync", "--yes")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Contains(t, out.stderr, "A/Y is left as it is")
	assert.SliceContains(t, dap.files(), "A/Y/02. T4.flac")

	assert.NoError(t, os.Remove(s.dst.path(".jeeves/syncing")))
	out2 := follow(dap)
	assert.Contains(t, out2, "A/Y: change tags of 1 file, remove 1 file")
}

// Whatever is left of a killed sync in the middle, nothing is removed here.
func TestAKilledMiddleLibrary(t *testing.T) {
	t.Parallel()
	s, dap := chain(t, "", "")
	dap.sync()
	had := dap.media()
	s.rename("X", "X", "Q")
	s.src.write("src/Y/.jeeves/overrides.toml", "[item]\ngenre = \"Jazz\"\n")
	s.src.addAlbum("src/N", "A", "N", 9)
	stopped := 0
	for at := 1; ; at += stride(3) {
		one := s.copyTo(t, filepath.Join(t.TempDir(), "ipod"))
		if !one.killedAt(at) {
			break
		}
		if !one.dst.exists(".jeeves/syncing") {
			continue
		}
		stopped++
		card := dap.copyTo(t, filepath.Join(t.TempDir(), "dap"))
		out := card.jeeves("sync", "--yes", "--from", one.dst.root)
		assert.NotContains(t, out.stdout, "removed", "%d", at)
		assert.True(t, len(card.media()) >= len(had), "%d: %v", at, card.files())
		one.sync()
		card.sync("--from", one.dst.root)
		assert.Equal(t, 4, len(card.files()), "%d: %v", at, card.files())
		if t.Failed() {
			t.Fatalf("killed at %d", at)
		}
	}
	assert.True(t, stopped > 2, "%d", stopped)
}

func TestManifestsOfTheMiddleThatCantBeRead(t *testing.T) {
	t.Parallel()
	s, dap := chain(t, "", "")
	dap.sync()
	s.remove("src/X")
	s.sync()
	s.dst.write(".jeeves/manifest/9.toml", "nonsense")
	out := dap.jeeves("sync", "--yes")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "9.toml")
	assert.Contains(t, out.stderr, "nothing is removed")
	assert.Equal(t, 3, len(dap.files()))

	assert.NoError(t, os.Remove(s.dst.path(".jeeves/manifest/9.toml")))
	assert.Contains(t, follow(dap), "A/X: remove")
}

func TestAMiddleLibraryWithoutItems(t *testing.T) {
	t.Parallel()
	s, dap := chain(t, "", "")
	dap.sync()
	assert.NoError(t, os.RemoveAll(s.dst.path(".jeeves/manifest")))
	before := stamped(t, dap.dst.root)
	assert.Contains(t, dap.fails(), "has no items")
	assert.Equal(t, before, stamped(t, dap.dst.root))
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

// md5s are the audio of each FLAC of the library.
func (s synced) md5s() map[string]string {
	s.t.Helper()
	out := map[string]string{}
	for _, name := range s.files() {
		md5 := run(s.t, "metaflac", "--show-md5sum", s.dst.path(name))
		out[strings.TrimSpace(md5)] = name
	}
	return out
}

// otherAudio gives a track of an album in the archive audio of another tone.
func (s synced) otherAudio(folder, file string, tone int) {
	s.t.Helper()
	lock := s.src.read(folder + "/.jeeves/lock.toml")
	at := strings.Index(lock, "name = \""+file+"\"\nhash = \"")
	start := at + strings.Index(lock[at:], "flac-md5:")
	end := start + strings.Index(lock[start:], "\"")
	s.src.write(folder+"/.jeeves/lock.toml", lock[:start]+"flac-md5:"+
		s.src.distinct(folder+"/"+file, tone)+lock[end:])
}

// An item of the middle one that moved out of the way of another and then
// failed isn't left with a part of its files.
func TestAParkedItemThatFailsInAFinishedRun(t *testing.T) {
	t.Parallel()
	src := newLibrary(t, music)
	src.addAlbum("src/X", "A", "X", 1, 2, 3)
	src.addAlbum("src/Y", "A", "Y", 4)
	s := newSynced(t, src, "convert = \"mp3-v9\"")
	// The first files get the same name.
	src.edit("src/X/.jeeves/lock.toml", "title = \"T1\"", "title = \"S\"", 1)
	src.edit("src/Y/.jeeves/lock.toml", "title = \"T4\"", "title = \"S\"", 1)
	s.sync()
	dap := newSyncedAs(t, s.dst, "dap", "")
	dap.sync()
	before := dap.media()
	s.rename("X", "X", "P")
	s.rename("Y", "Y", "X")
	s.otherAudio("src/X", "t2.flac", 40)
	broken := s.broken("lame", "exit 1")
	assert.Equal(t, 1, s.run(broken, "", "sync", "--yes").code)
	// The other one leaves the folder again, and it fails again.
	s.rename("Y", "X", "Z")
	assert.Equal(t, 1, s.run(broken, "", "sync", "--yes").code)
	assert.False(t, s.dst.exists(".jeeves/syncing"))

	out := dap.jeeves("sync", "--yes")
	assert.Equal(t, 1, out.code, "%s", out.stdout)
	for name, content := range before {
		if strings.HasPrefix(name, "A/X/") {
			assert.True(t, dap.dst.exists(name) && dap.dst.read(name) == content,
				"%s went: %s", name, out.stdout)
		}
	}
	s.sync()
	follow(dap)
}

// Three albums change places, which leaves their folders holding other audio
// while one of them is missing.
func albumsThatChangePlaces(t *testing.T, extra string) (s, dap synced) {
	t.Helper()
	s = four(t, extra)
	dap = newSyncedAs(t, s.dst, "dap", "")
	dap.sync()
	s.rename("X", "X", "Y")
	s.rename("Y", "Y", "Z")
	s.rename("Z", "Z", "X")
	return s, dap
}

func TestAlbumsThatChangePlacesAndAreKilled(t *testing.T) {
	t.Parallel()
	s, dap := albumsThatChangePlaces(t, "")
	had := dap.md5s()
	for at := 1; ; at += stride(2) {
		one := s.copyTo(t, filepath.Join(t.TempDir(), "ipod"))
		if !one.killedAt(at) {
			break
		}
		if !one.dst.exists(".jeeves/syncing") {
			continue
		}
		card := dap.copyTo(t, filepath.Join(t.TempDir(), "dap"))
		out := card.jeeves("sync", "--yes", "--from", one.dst.root)
		got := card.md5s()
		for md5, name := range had {
			if _, ok := got[md5]; !ok {
				t.Fatalf("killed at %d: the audio of %s is gone\n%s%s", at, name,
					out.stdout, out.stderr)
			}
		}
		one.sync()
		card.sync("--from", one.dst.root)
		assert.Equal(t, 4, len(card.md5s()), "%d", at)
	}
}

func TestAlbumsThatChangePlacesAndOneFails(t *testing.T) {
	t.Parallel()
	s, dap := albumsThatChangePlaces(t, "convert = \"mp3-v9\"")
	hashes := func() []string {
		var out []string
		for _, m := range dap.manifests() {
			out = append(out, strings.Split(strings.Split(m, "\nhash = '")[1], "'")[0])
		}
		return out
	}
	had := hashes()
	s.otherAudio("src/Y", "t1.flac", 50)
	assert.Equal(t, 1, s.run(s.broken("lame", "exit 1"), "", "sync", "--yes").code)
	assert.False(t, s.dst.exists(".jeeves/syncing"))

	out := dap.jeeves("sync", "--yes")
	assert.Equal(t, 1, out.code, "%s", out.stdout)
	for _, hash := range had {
		assert.SliceContains(t, hashes(), hash, "%s", out.stdout)
	}
	s.sync()
	follow(dap)
}

func TestTwoManifestsOfOneFolderInTheMiddle(t *testing.T) {
	t.Parallel()
	s, dap := chain(t, "", "")
	dap.sync()
	other := strings.NewReplacer("source = 'src/X'", "source = 'src/gone'",
		"name = '0", "name = '9").Replace(s.dst.read(".jeeves/manifest/1.toml"))
	s.dst.write(".jeeves/manifest/9.toml", other)
	before := dap.media()
	assert.Contains(t, dap.fails(), "is of the same folder as 1.toml")
	assert.Equal(t, before, dap.media())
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
