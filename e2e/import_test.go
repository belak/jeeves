//go:build testhooks

package e2e

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"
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
		l.idTag(target, "1-02"),
		"MUSICBRAINZ_ALBUMARTISTID=aaaaaaaa-0000-0000-0000-000000000001",
		"MUSICBRAINZ_ALBUMARTISTID=aaaaaaaa-0000-0000-0000-000000000002",
		"MUSICBRAINZ_ALBUMID=" + releaseID,
		"MUSICBRAINZ_ARTISTID=aaaaaaaa-0000-0000-0000-000000000001",
		"MUSICBRAINZ_ARTISTID=aaaaaaaa-0000-0000-0000-000000000002",
		"MUSICBRAINZ_RELEASEGROUPID=" + groupID,
		"MUSICBRAINZ_RELEASETRACKID=rt-2",
		"MUSICBRAINZ_TRACKID=rec-2",
		"ORIGINALDATE=1999",
		"REPLAYGAIN_ALBUM_GAIN=2.74 dB",
		"REPLAYGAIN_ALBUM_PEAK=0.302124",
		"REPLAYGAIN_TRACK_GAIN=2.74 dB",
		"REPLAYGAIN_TRACK_PEAK=0.302124",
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
		`metadata = 'musicbrainz:` + releaseID + `'`,
		`metadata_id = 'rt-2'`,
		`artist_credit = ['The Band', ' feat. ', 'Guest']`,
		`[file.'2-01']`,
	} {
		assert.Contains(t, lock, line+"\n")
	}
	assert.Contains(t, lock, "fetched = 2")

	// It is there now.
	out = s.fails(l, "import", "--yes", "--metadata", releaseID, "../rip")
	assert.Contains(t, out, "already exists")
	assertImported(t, l)
}

// The core tests try every point. This kills a real process early and late.
func TestAKillWhileImportingLeavesAllOrNothing(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	for _, at := range []int{3, 10} {
		l := rip(t)
		before := l.input()
		cmd := s.command(l, importRip...)
		cmd.Env = append(cmd.Env, "JEEVES_CRASH_AT="+strconv.Itoa(at))
		out, err := cmd.CombinedOutput()
		assert.Error(t, err, "%d: %s", at, out)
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
