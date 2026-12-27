package e2e

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"
	"golang.org/x/sys/unix"
)

const target = "The Band & Guest/Test Release (2001)"

// rip is a library beside a rip without tags, split into a folder for each
// disc.
func rip(t *testing.T) library {
	t.Helper()
	l := newLibrary(t, music)
	l.flac("../rip/CD1/01. first.flac", 1, []tag{{"ENCODER", "X"}})
	l.flac("../rip/CD1/02. second.flac", 2, nil)
	l.flac("../rip/CD2/01. third.flac", 3, nil)
	l.write("../rip/CD1/rip.log", "log one")
	l.write("../rip/scans/front.png", "scan")
	l.write("../rip/.DS_Store", "junk")
	return l
}

// input is everything in a rip.
func (l library) input() map[string]string {
	l.t.Helper()
	return snapshot(l.t, l.path("../rip"))
}

// contents lists the files of a library.
func (l library) contents() []string {
	l.t.Helper()
	var out []string
	for path := range snapshot(l.t, l.root) {
		out = append(out, strings.TrimPrefix(path, l.root+"/"))
	}
	slices.Sort(out)
	return out
}

func assertImported(t *testing.T, l library) {
	t.Helper()
	l.assertSettled()
	assert.Equal(t, []string{
		".jeeves/library.toml",
		target + "/.jeeves/lock.toml",
		target + "/1.01. First.flac",
		target + "/1.02. Second.flac",
		target + "/2.01. Third.flac",
		target + "/CD1/rip.log",
		target + "/scans/front.png",
	}, l.contents())
	entries, err := os.ReadDir(l.path(target + "/.jeeves"))
	assert.NoError(t, err)
	assert.Equal(t, 1, len(entries))
	assert.Equal(t, []string{
		"ALBUM=Test Release",
		"ALBUMARTIST=The Band & Guest",
		"ALBUMARTISTSORT=Band, The & Guest",
		"ARTIST=The Band feat. Guest",
		"DATE=2001-05-02",
		"DISCNUMBER=1",
		"DISCTOTAL=2",
		"MUSICBRAINZ_ALBUMARTISTID=aaaaaaaa-0000-0000-0000-000000000001",
		"MUSICBRAINZ_ALBUMARTISTID=aaaaaaaa-0000-0000-0000-000000000002",
		"MUSICBRAINZ_ALBUMID=" + releaseID,
		"MUSICBRAINZ_ARTISTID=aaaaaaaa-0000-0000-0000-000000000001",
		"MUSICBRAINZ_ARTISTID=aaaaaaaa-0000-0000-0000-000000000002",
		"MUSICBRAINZ_RELEASEGROUPID=" + groupID,
		"MUSICBRAINZ_RELEASETRACKID=rt-2",
		"MUSICBRAINZ_TRACKID=rec-2",
		"ORIGINALDATE=1999",
		"TITLE=Second",
		"TRACKNUMBER=2",
		"TRACKTOTAL=2",
	}, l.tags(target+"/1.02. Second.flac"))
}

var importRip = []string{"import", "--yes", "--metadata", releaseID, "../rip"}

func TestARipBecomesASettledItem(t *testing.T) {
	t.Parallel()
	l, s := rip(t), newServer(t)
	before := l.input()
	url := "https://musicbrainz.org/release/" + releaseID
	out := s.run(l, "import", "--yes", "--metadata", url, "../rip")
	assert.Contains(t, out, "- CD1/01. first.flac\n")
	assert.Contains(t, out, "- X\n", "a lost tag is shown")
	assert.Contains(t, out, "imported "+target+"\n")
	assert.NotContains(t, out, "warning")
	assertImported(t, l)
	assert.False(t, l.exists(".jeeves/import"))
	assert.Equal(t, before, l.input(), "the input is left alone")

	tags := l.tags(target + "/1.01. First.flac")
	assert.SliceContains(t, tags, "COMPOSER=Comp One, Comp Two")
	assert.SliceContains(t, tags, "COMPOSERSORT=One, Comp, Two, Comp")

	lock := l.read(target + "/.jeeves/lock.toml")
	for _, line := range []string{
		`metadata = "musicbrainz:` + releaseID + `"`,
		`metadata_id = "rt-2"`,
		`artist_credit = ["The Band", " feat. ", "Guest"]`,
		`[file."2-01"]`,
	} {
		assert.Contains(t, lock, line+"\n")
	}
	assert.Contains(t, lock, "fetched = 2")

	// It is there now.
	out = s.fails(l, "import", "--yes", "--metadata", releaseID, "../rip")
	assert.Contains(t, out, "already exists")
	assertImported(t, l)
}

func TestAKillWhileImportingLeavesAllOrNothing(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	for at := 1; ; at++ {
		l := rip(t)
		before := l.input()
		cmd := s.command(l, importRip...)
		cmd.Env = append(cmd.Env, "JEEVES_CRASH_AT="+strconv.Itoa(at))
		out, err := cmd.CombinedOutput()
		if err == nil {
			assert.True(t, at > 10, "only %d crash points", at)
			break
		}
		status := cmd.ProcessState.Sys().(syscall.WaitStatus)
		assert.Equal(t, syscall.SIGKILL, status.Signal(), "%d: %s", at, out)
		assert.Equal(t, before, l.input(), "%d", at)
		if !l.exists(target) {
			assert.Equal(t, "0 items\n", l.jeeves("status").stdout, "%d", at)
			s.run(l, importRip...)
			assert.False(t, l.exists(".jeeves/import"), "%d", at)
		}
		assertImported(t, l)
	}
}

func TestAFullDiskWhileImporting(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	for at := 1; ; at++ {
		l := rip(t)
		before := l.input()
		cmd := s.command(l, importRip...)
		cmd.Env = append(cmd.Env, "JEEVES_FAIL_AT="+strconv.Itoa(at)+":"+
			strconv.Itoa(int(syscall.ENOSPC)))
		out, err := cmd.CombinedOutput()
		if err == nil {
			assert.True(t, at > 6, "only %d flushes", at)
			break
		}
		assert.Equal(t, 1, cmd.ProcessState.ExitCode(), "%d: %s", at, out)
		assert.Contains(t, string(out), "no space left on device", "%d", at)
		assert.Equal(t, before, l.input(), "%d", at)
		assert.False(t, l.exists(".jeeves/import"), "%d: %s", at, out)
		if l.exists(target) {
			assert.Contains(t, string(out), "was added", "%d", at)
		} else {
			assert.Equal(t, []string{".jeeves/library.toml"}, l.contents(),
				"%d", at)
			assert.False(t, l.exists("The Band & Guest"), "%d", at)
			s.run(l, importRip...)
		}
		assertImported(t, l)
	}
}

func TestADryRunOfAnImportWritesNothing(t *testing.T) {
	t.Parallel()
	l, s := rip(t), newServer(t)
	before := snapshot(t, filepath.Dir(l.root))
	out := s.run(l, "import", "--dry-run", "--metadata", releaseID, "../rip")
	assert.Contains(t, out, "+ 1.02. Second.flac\n")
	assert.Equal(t, before, snapshot(t, filepath.Dir(l.root)))
	assert.False(t, l.exists(".jeeves/import"))
}

func TestTheTagsCanNameTheRelease(t *testing.T) {
	t.Parallel()
	l, s := newLibrary(t, music), newServer(t)
	tags := func(track string) []tag {
		return []tag{
			{"MUSICBRAINZ_ALBUMID", releaseID},
			{"MUSICBRAINZ_RELEASETRACKID", track},
		}
	}
	l.flac("../rip/a.flac", 1, tags("rt-3"))
	l.flac("../rip/b.flac", 2, tags("rt-1"))
	out := s.run(l, "import", "--yes", "../rip")
	assert.Contains(t, out, "warning: no file for 1-02\n")
	assert.True(t, l.exists(target+"/2.01. Third.flac"))
	l.assertSettled()
	// Every request is for the release itself.
	requests := s.requests()
	assert.Equal(t, 1, len(requests), "%v", requests)
}

// The first of several values decides, whatever the others say.
func TestMatchingUsesFirstValues(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	albums := []tag{
		{"MUSICBRAINZ_ALBUMID", releaseID}, {"MUSICBRAINZ_ALBUMID", otherID},
	}
	own := [][]tag{
		{{"TRACKNUMBER", "1/2"}, {"TRACKNUMBER", "2"},
			{"DISCNUMBER", "2"}, {"DISCNUMBER", "1"}},
		{{"MUSICBRAINZ_RELEASETRACKID", "rt-2"},
			{"MUSICBRAINZ_RELEASETRACKID", "rt-1"}},
		{{"MUSICBRAINZ_TRACKID", "rec-1"}, {"MUSICBRAINZ_TRACKID", "rec-3"}},
	}
	for _, ext := range []string{"flac", "mp3"} {
		l := newLibrary(t, music)
		for i, tags := range own {
			path := "../rip/" + strconv.Itoa(i) + "." + ext
			all := append(slices.Clone(albums), tags...)
			if ext == "flac" {
				l.flac(path, i+1, all)
			} else {
				l.mp3(path, i+1)
				l.setTags(path, all)
			}
		}
		out := s.run(l, "import", "--yes", "../rip")
		for i, name := range []string{
			"2.01. Third", "1.02. Second", "1.01. First",
		} {
			assert.Contains(t, out, "- "+strconv.Itoa(i)+"."+ext+
				"\n    + "+name+"."+ext+"\n")
		}
		assert.Contains(t, out,
			"mb_albumid:\n    - "+releaseID+"\n    - "+otherID+"\n")
		l.assertSettled()
	}
}

func TestYesNeverPicksAMatch(t *testing.T) {
	t.Parallel()
	l, s := rip(t), newServer(t)
	assert.Contains(t, s.fails(l, "import", "--yes", "../rip"),
		"use --metadata ID")
	// Nor does a run without a terminal.
	assert.Contains(t, s.fails(l, "import", "../rip"), "use --metadata ID")
	assert.Equal(t, 0, len(s.requests()))
	assert.False(t, l.exists(target))
}

func TestAMatchIsChosenFromASearch(t *testing.T) {
	t.Parallel()
	l, s := newLibrary(t, music), newServer(t)
	tags := []tag{{"ALBUM", `A "Q"`}, {"ARTIST", "Band"}}
	l.flac("../rip/01. a.flac", 1, tags)
	l.flac("../rip/02. b.flac", 2, tags)

	out := s.typed(l, "", "1\ny\n", "import", "../rip")
	assert.Contains(t, out, "  1. Test Release | The Band | 1999 US | CD | "+
		"2 tracks | lengths fit\n")
	assert.Contains(t, out, "2xCD | 3 tracks | not the 2 files here")
	requests := s.requests()
	// The close one was looked up, and choosing it didn't do that again.
	assert.Equal(t, 2, len(requests), "%v", requests)
	assert.Contains(t, requests[0],
		"query=release%3A%22A+%5C%22Q%5C%22%22+AND+artist%3A%22Band%22")
	assert.Contains(t, requests[0], "limit=25")
	assert.Contains(t, requests[1], otherID)
	assert.True(t, l.exists("The Band/Test Release (1999)/02. Other.flac"),
		"%s", out)
	l.assertSettled()
}

func TestThePromptSearchesAndTakesIDs(t *testing.T) {
	t.Parallel()
	l, s := rip(t), newServer(t)
	group := "https://musicbrainz.org/release-group/" + groupID

	// An untagged rip has nothing to search for by itself.
	out := s.typed(l, "", "Test / Band\n"+group+"\n7\n\n", "import", "../rip")
	assert.Contains(t, out, "found nothing")
	assert.Contains(t, out, "nothing was imported")
	requests := strings.Join(s.requests(), "\n")
	assert.Contains(t, requests,
		"release%3A%22Test%22+AND+artist%3A%22Band%22")
	assert.Contains(t, requests, "rgid%3Abbbbbbbb-")
	assert.False(t, l.exists(target))

	out = s.typed(l, "", releaseID+"\nn\n", "import", "../rip")
	assert.Contains(t, out, "nothing was changed")
	assert.False(t, l.exists(target))
	// The end of the input means no.
	out = s.typed(l, "", releaseID+"\n\x04", "import", "../rip")
	assert.Contains(t, out, "nothing was changed")
	assert.False(t, l.exists(target))
	// Just Enter means yes.
	out = s.typed(l, "", releaseID+"\n\n", "import", "../rip")
	assert.Contains(t, out, "Import this? [Y/n/e] ")
	assertImported(t, l)
}

func TestLengthsThatDifferAreWarnings(t *testing.T) {
	t.Parallel()
	l, s := rip(t), newServer(t)
	s.set(releaseID,
		strings.Replace(release, `"length": 100`, `"length": 65000`, 1))
	out := s.run(l, importRip...)
	assert.Contains(t, out, "warning: 1-01 is 0:00 long, but should be 1:05\n")
}

func TestAnMP3IsCopiedAsItIs(t *testing.T) {
	t.Parallel()
	l, s := newLibrary(t, music), newServer(t)
	hash := l.mp3("../rip/01 - x.mp3", 1)
	l.setTags("../rip/01 - x.mp3", []tag{{"TITLE", "x"}, {"MOOD", "Sad"}})
	out := s.run(l, "import", "--yes", "--metadata", otherID, "../rip")
	assert.Contains(t, out, "- Sad\n")
	l.assertSettled()
	path := "The Band/Test Release (1999)"
	assertBare(t, l, path+"/01. First.mp3", hash)
	assert.SliceContains(t,
		l.taglib("tags", path+"/01. First.mp3"), "TITLE=First")
	assert.Contains(t, l.read(path+"/.jeeves/lock.toml"), `hash = "`+hash+`"`)
}

func TestKeptTagsBecomeOverrides(t *testing.T) {
	t.Parallel()
	l, s := newLibrary(t, music), newServer(t)
	tags := func(title string) []tag {
		return []tag{
			{"ALBUM", "Demo"}, {"ALBUMARTIST", "Me"}, {"ARTIST", "Me"},
			{"DATE", "last year"}, {"GENRE", "Noise"}, {"TITLE", title},
			{"MUSICBRAINZ_TRACKID", "x"},
		}
	}
	l.flac("../rip/01. x.flac", 1, tags("One"))
	l.flac("../rip/02. Two.flac", 2, tags("")[:5])
	out := s.run(l, "import", "--yes", "--keep-tags", "../rip")
	assert.Contains(t, out, "- last year\n", "it isn't a date")
	l.assertSettled()
	assert.Equal(t, 0, len(s.requests()))

	assert.Equal(t, "[item]\nalbum = \"Demo\"\nalbumartist = \"Me\"\n"+
		"genre = \"Noise\"\nartist = \"Me\"\ndisc = 1\n\n"+
		"[file.\"1-01\"]\ntitle = \"One\"\nnumber = 1\n\n"+
		"[file.\"1-02\"]\ntitle = \"Two\"\nnumber = 2\n",
		l.read("Me/Demo/.jeeves/overrides.toml"))
	lock := l.read("Me/Demo/.jeeves/lock.toml")
	assert.Contains(t, lock, "metadata = \"none\"\n")
	assert.NotContains(t, lock, "fetched")

	// There is nothing to fetch, and it can be given a release later.
	assert.Equal(t, "no changes\n", s.run(l, "update", "--yes"))
	s.run(l, "update", "--yes", "--metadata", otherID, "Me/Demo")
	l.assertSettled()
	assert.SliceContains(t, l.tags("Me/Demo (1999)/02. Two.flac"),
		"MUSICBRAINZ_TRACKID=rec-9")
}

// A field that holds one value keeps the first of several, and the review
// shows them all, even for one that it usually only counts.
func TestKeptTagsWithSeveralValues(t *testing.T) {
	t.Parallel()
	l, s := newLibrary(t, music), newServer(t)
	l.flac("../rip/01. x.flac", 1, []tag{
		{"ALBUM", "Demo"}, {"ALBUMARTIST", "Me"},
		{"ALBUMARTISTSORT", "Me, Sorted"}, {"ALBUMARTISTSORT", "You, Sorted"},
		{"ARTIST", "Me"}, {"ARTIST", "You"},
		{"COMPILATION", "1"}, {"COMPILATION", "0"},
		{"GENRE", "Noise"}, {"GENRE", "Drone"},
		{"TITLE", "One"}, {"TITLE", "Uno"},
		{"TRACKNUMBER", "3/9"}, {"TRACKNUMBER", "4"},
	})
	out := s.run(l, "import", "--yes", "--keep-tags", "../rip")
	for _, shown := range []string{
		"albumartist_sort:\n    - Me, Sorted\n    - You, Sorted\n    + Me, Sorted\n",
		"artist:\n    - Me\n    - You\n    + Me\n",
		"genre:\n    - Noise\n    - Drone\n    + Noise\n",
		"title:\n    - One\n    - Uno\n    + One\n",
	} {
		assert.Contains(t, out, shown)
	}
	l.assertSettled()
	assert.Equal(t, "[item]\nalbum = \"Demo\"\nalbumartist = \"Me\"\n"+
		"albumartist_sort = \"Me, Sorted\"\ngenre = \"Noise\"\n"+
		"compilation = true\nartist = \"Me\"\ndisc = 1\n\n"+
		"[file.\"1-03\"]\ntitle = \"One\"\nnumber = 3\n",
		l.read("Me/Demo/.jeeves/overrides.toml"))
}

func TestThePromptCanKeepTheTags(t *testing.T) {
	t.Parallel()
	l, s := newLibrary(t, music), newServer(t)
	l.flac("../rip/01. One.flac", 1,
		[]tag{{"ALBUM", "Demo"}, {"ALBUMARTIST", "Me"}})
	out := s.typed(l, "", "TAGS\ny\n", "import", "../rip")
	assert.Contains(t, l.read("Me/Demo/.jeeves/lock.toml"),
		"metadata = \"none\"\n", "%s", out)
	l.assertSettled()
}

// refused imports something that can't be, and checks that nothing changes.
func refused(t *testing.T, s *server, l library, path, problem string) {
	t.Helper()
	before := snapshot(t, filepath.Dir(l.root))
	out := s.fails(l, "import", "--yes", "--metadata", releaseID, path)
	assert.Contains(t, out, problem)
	assert.Equal(t, before, snapshot(t, filepath.Dir(l.root)), "%s", problem)
	assert.False(t, l.exists(".jeeves/import"), "%s", problem)
}

func TestInputThatCannotBeImported(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	cases := map[string]struct {
		prepare func(library)
		problem string
	}{
		"other audio": {func(l library) { l.write("../rip/03. x.M4A", "ftyp") },
			"only FLAC, MP3, WAV, and AIFF can be imported: 03. x.M4A"},
		"wav": {func(l library) { l.write("../rip/03. x.wav", "RIFF") },
			"WAV and AIFF can't be imported yet: 03. x.wav"},
		"aiff": {func(l library) { l.write("../rip/CD1/x.AIF", "FORM") },
			"WAV and AIFF can't be imported yet: CD1/x.AIF"},
		"other folder": {func(l library) {
			l.flac("../rip/Bonus/01. x.flac", 4, nil)
		}, "disc folders such as CD1: Bonus/01. x.flac"},
		"no track": {func(l library) { l.flac("../rip/07. x.flac", 4, nil) },
			"no match: 07. x.flac"},
		"two without tracks": {func(l library) {
			l.flac("../rip/07. x.flac", 4, nil)
			l.flac("../rip/08. y.flac", 5, nil)
		}, "no match: 07. x.flac\n  no match: 08. y.flac"},
		"name taken": {func(l library) {
			l.write("../rip/1.01. first.FLAC/x", "a folder with that name")
		}, "1-01 needs a name that is taken"},
		"damaged": {func(l library) {
			path := "../rip/CD2/01. third.flac"
			flac := []byte(l.read(path))
			flac[len(flac)-20] ^= 0xff
			l.write(path, string(flac))
		}, "01. third.flac: the audio is damaged"},
		"cut": {func(l library) {
			path := "../rip/CD2/01. third.flac"
			flac := l.read(path)
			l.write(path, flac[:len(flac)-100])
		}, "the audio is damaged"},
		"managed": {func(l library) { l.write("../rip/.jeeves/lock.toml", "") },
			"already managed by jeeves"},
		"managed below": {func(l library) {
			l.write("../rip/CD1/.jeeves/overrides.toml", "")
		}, "already managed by jeeves"},
		"synced": {func(l library) {
			l.write("../rip/.jeeves/library.toml", "sync_from = \"/x\"\n")
		}, "is a synced library"},
		"holds a synced library": {func(l library) {
			l.write("../rip/scans/.jeeves/library.toml", "sync_from = \"/x\"\n")
		}, "is a synced library"},
		"in a synced library": {func(l library) {
			l.write("../.jeeves/library.toml", "sync_from = \"/x\"\n")
		}, "is a synced library"},
		"unreadable settings above": {func(l library) {
			l.write("../.jeeves/library.toml", "nonsense")
		}, "library.toml"},
		"link": {func(l library) {
			assert.NoError(l.t,
				os.Symlink("rip.log", l.path("../rip/CD1/link.log")))
		}, "CD1/link.log: not a regular file"},
		"pipe": {func(l library) {
			assert.NoError(l.t, unix.Mkfifo(l.path("../rip/pipe"), 0o644))
		}, "pipe: not a regular file"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := rip(t)
			c.prepare(l)
			if name == "pipe" {
				// A snapshot can't read it.
				out := s.fails(l, importRip...)
				assert.Contains(t, out, c.problem)
				assert.False(t, l.exists(target))
				return
			}
			refused(t, s, l, "../rip", c.problem)
		})
	}

	l := rip(t)
	l.write("new/a.txt", "")
	refused(t, s, l, "new", "already in the library")
	refused(t, s, l, ".", "already in the library")
	refused(t, s, l, "..", "holds the library")
	l.write("../empty/notes.txt", "")
	refused(t, s, l, "../empty", "nothing to import")
	refused(t, s, l, "../rip/scans/front.png", "not a folder")
	refused(t, s, l, "../missing", "no such file")
	// However it is spelled, where the filesystem ignores letter case.
	if l.exists("NEW") {
		refused(t, s, l, "../LIBRARY/new", "already in the library")
	}

	missing := "33333333-2222-3333-4444-555555555555"
	out := s.fails(l, "import", "--yes", "--metadata", missing, "../rip")
	assert.Contains(t, out, "doesn't exist")
	out = s.fails(l, "import", "--yes", "--metadata", "Test", "../rip")
	assert.Contains(t, out, "not a MusicBrainz release: Test")
}

func TestBooksCannotBeImportedYet(t *testing.T) {
	t.Parallel()
	l := newLibrary(t, "version = 1\nkind = \"books\"\n\n[names]\n"+
		"path = [\"{{ title }}\"]\nfile = \"{{ title }}\"\n")
	l.write("../rip/a.epub", "x")
	out := l.jeeves("import", "--yes", "../rip")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "books can't be imported yet")
}

func TestImportUsage(t *testing.T) {
	t.Parallel()
	l := newLibrary(t, music)
	for _, args := range [][]string{
		{"import"}, {"import", "a", "b"}, {"import", ""},
		{"import", "--keep-tags", "--metadata", releaseID, "a"},
		{"import", "--metadata", "", "a"},
		{"import", "--yes", "--dry-run", "a"},
	} {
		assert.Equal(t, 2, l.jeeves(args...).code, "%q", args)
	}
}

// The other run takes the folder while this one's review is shown.
func TestATargetThatIsTakenMeanwhile(t *testing.T) {
	t.Parallel()
	l, s := rip(t), newServer(t)
	meanwhile := s.env() + " " + jeeves + " -C '" + l.root +
		"' import --yes --metadata " + releaseID + " '" + l.path("../rip") + "'"
	out := s.typed(l, meanwhile, "y\n",
		"import", "--metadata", releaseID, "../rip")
	assert.Contains(t, out, "the folder it needs already exists")
	assertImported(t, l)
	assert.False(t, l.exists(".jeeves/import"))
}

func TestTwoImportsAtOnce(t *testing.T) {
	t.Parallel()
	l, s := rip(t), newServer(t)
	var wait sync.WaitGroup
	outputs := make([]string, 4)
	errs := make([]error, 4)
	for i := range outputs {
		wait.Add(1)
		cmd := s.command(l, importRip...)
		go func() {
			defer wait.Done()
			out, err := cmd.CombinedOutput()
			outputs[i], errs[i] = string(out), err
		}()
	}
	wait.Wait()
	won := 0
	for i, err := range errs {
		if err == nil {
			won++
		} else {
			assert.Contains(t, outputs[i], "already exists")
		}
	}
	assert.Equal(t, 1, won, "%v", outputs)
	assertImported(t, l)
	assert.False(t, l.exists(".jeeves/import"))
}

func TestOnlyDeadStagingIsCleared(t *testing.T) {
	t.Parallel()
	l, s := rip(t), newServer(t)
	l.write(".jeeves/import/dead/.jeeves/lock.toml", "")
	l.write(".jeeves/import/dead/01.flac", "x")
	l.write(".jeeves/import/half/x", "x")
	l.write(".jeeves/import/alive/.jeeves/lock.toml", "")
	folder, err := os.Open(l.path(".jeeves/import/alive/.jeeves"))
	assert.NoError(t, err)
	t.Cleanup(func() { _ = folder.Close() })
	assert.NoError(t, unix.Flock(int(folder.Fd()), unix.LOCK_EX))

	s.run(l, importRip...)
	assert.False(t, l.exists(".jeeves/import/dead"))
	assert.False(t, l.exists(".jeeves/import/half"))
	assert.True(t, l.exists(".jeeves/import/alive/.jeeves/lock.toml"))
}

func TestAnInputThatChangesAfterTheReview(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	for name, change := range map[string]string{
		"a tag":           "metaflac --set-tag=GENRE=x 'CD1/02. second.flac'",
		"the audio":       "cp 'CD2/01. third.flac' 'CD1/02. second.flac'",
		"a log":           "echo more >> CD1/rip.log",
		"a log that goes": "rm CD1/rip.log",
	} {
		l := rip(t)
		out := s.typed(l, "cd '"+l.path("../rip")+"' && "+change, "y\n",
			"import", "--metadata", releaseID, "../rip")
		assert.Contains(t, out, "error: ", "%s", name)
		assert.NotContains(t, out, "imported", "%s", name)
		assert.Equal(t, []string{".jeeves/library.toml"}, l.contents(),
			"%s: %s", name, out)
		assert.False(t, l.exists(".jeeves/import"), "%s", name)
		assert.False(t, l.exists("The Band & Guest"), "%s", name)
	}
}

func TestATargetFolderThatIsTaken(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	// Another case or Unicode form is the same name, whatever the filesystem.
	for _, there := range []string{
		target,
		"The Band & Guest/TEST RELEASE (2001)",
	} {
		l := rip(t)
		l.write(there+"/x", "x")
		out := s.fails(l, importRip...)
		assert.Contains(t, out, "the folder it needs already exists", "%s", there)
		assert.False(t, l.exists(".jeeves/import"))
		assert.False(t, l.exists(there+"/.jeeves"))
	}

	l := rip(t)
	s.set(releaseID, strings.ReplaceAll(release, "Test Release", "Caf\u00e9"))
	l.write("The Band & Guest/Cafe\u0301 (2001)/x", "x")
	assert.Contains(t, s.fails(l, importRip...), "already exists")

	// A parent with another spelling keeps it, where that is the same folder.
	l = rip(t)
	s.set(releaseID, release)
	l.write("the band & guest/x", "x")
	s.run(l, importRip...)
	l.assertSettled()
}

func TestControlCharactersAreNeverPrinted(t *testing.T) {
	t.Parallel()
	l, s := rip(t), newServer(t)
	s.set(releaseID, strings.ReplaceAll(release,
		"Test Release", `Bad\u001b[2J\u009b1m\nTitle`))
	l.write("../rip/x\x1b[31m.log", "x")
	out := s.run(l, importRip...)
	assert.False(t, strings.ContainsAny(out, "\x1b\u009b"), "%q", out)
	out = s.typed(l, "", "Bad\nn\n\n", "import", "--dry-run", "../rip")
	assert.False(t, strings.ContainsAny(out, "\x1b\u009b"), "%q", out)
	assert.Contains(t, out, `Bad\u{1b}[2J\u{9b}1m\nTitle`)
}

func TestAServerThatFails(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	for name, body := range map[string]string{
		"garbage":   "<html>",
		"nothing":   "",
		"no ID":     "{}",
		"wrong":     `{"id": 7}`,
		"no tracks": `{"id": "` + releaseID + `", "title": "x"}`,
		"too much":  `{"id": "` + strings.Repeat("x", 33<<20) + `"}`,
		"twice": strings.Replace(release, `"position": 2,
          "number": "2",`, `"position": 1,
          "number": "2",`, 1),
	} {
		l := rip(t)
		s.set(releaseID, body)
		s.requests()
		out := s.fails(l, importRip...)
		assert.Contains(t, out, "error: ", "%s", name)
		assert.Equal(t, []string{".jeeves/library.toml"}, l.contents(), "%s", name)
		assert.False(t, l.exists(".jeeves/import"), "%s", name)
	}
}

func TestAFlacThatMayBeCut(t *testing.T) {
	t.Parallel()
	l, s := newLibrary(t, music), newServer(t)
	path := "../rip/01. x.flac"
	l.flac(path, 1, []tag{{"ALBUM", "A"}, {"ALBUMARTIST", "Me"}})
	flac := []byte(l.read(path))
	// STREAMINFO ends with the length and the MD5.
	flac[4+4+13] &= 0xf0
	copy(flac[4+4+14:], make([]byte, 20))
	l.write(path, string(flac))
	out := s.run(l, "import", "--yes", "--keep-tags", "../rip")
	assert.Contains(t, out,
		"warning: can't tell whether 01. x.flac is complete\n")
	l.assertSettled()

	// An entry with its length says enough.
	out = s.run(l, "import", "--dry-run", "--metadata", otherID, "../rip")
	assert.NotContains(t, out, "complete")
}

func TestAProgramThatFailsLeavesNothing(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	real, err := exec.LookPath("flac")
	assert.NoError(t, err)
	for name, c := range map[string]struct{ path, want string }{
		"missing": {t.TempDir(), "can't run flac: "},
		"killed":  {script(t, "kill -9 $$"), "flac was stopped"},
		// It passes the input, and then fails on the copies.
		"fails later": {script(t, `n="`+t.TempDir()+`/n"; echo >> "$n"
			[ $(wc -l < "$n") -gt 3 ] && exit 1
			exec `+real+` "$@"`), "the audio is damaged"},
	} {
		l := rip(t)
		cmd := s.command(l, importRip...)
		cmd.Env = append(cmd.Env, "PATH="+c.path+":/bin:/usr/bin")
		if name == "missing" {
			cmd.Env = append(cmd.Env, "PATH="+c.path)
		}
		out, err := cmd.CombinedOutput()
		assert.Error(t, err, "%s", name)
		assert.Contains(t, string(out), c.want, "%s", name)
		assert.Equal(t, []string{".jeeves/library.toml"}, l.contents(), "%s", name)
		assert.False(t, l.exists(".jeeves/import"), "%s", name)
	}
}

// A build for tests has no server but a test's.
func TestATestBuildNeedsAFakeServer(t *testing.T) {
	t.Parallel()
	l := rip(t)
	before := snapshot(t, l.root)
	out, err := l.jeevesEnv([]string{"JEEVES_MUSICBRAINZ_URL="}, importRip...)
	assert.Error(t, err)
	assert.Contains(t, out, "JEEVES_MUSICBRAINZ_URL isn't set")
	assert.Equal(t, before, snapshot(t, l.root))
}

// Without the testhooks tag, there is no way to change the server.
func TestANormalBuildHasNoTestHooks(t *testing.T) {
	t.Parallel()
	program := filepath.Join(t.TempDir(), "jeeves")
	build := exec.Command("go", "build", "-o", program, "../cmd/jeeves")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := build.CombinedOutput()
	assert.NoError(t, err, "%s", out)
	content, err := os.ReadFile(program)
	assert.NoError(t, err)
	for _, name := range []string{
		"JEEVES_MUSICBRAINZ_URL", "JEEVES_CRASH_AT", "JEEVES_FAIL_AT",
		"JEEVES_RUN_AT",
	} {
		assert.False(t, bytes.Contains(content, []byte(name)), "%s", name)
	}
	assert.Error(t, checkTestBuild(program))
}
