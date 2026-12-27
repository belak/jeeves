//go:build testhooks

package e2e

// What sync protects, and what it says.

import (
	"os"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// approved runs sync --yes, with a command run once the changes are approved.
// In it, $1 is the root of the synced library.
func (s synced) approved(command string) output {
	s.t.Helper()
	return s.run([]string{"JEEVES_RUN_AT=approved:" + command}, "",
		"sync", "--yes")
}

func TestAnItemThatFailsInASwapCostsOnlyItsOwnCopy(t *testing.T) {
	t.Parallel()
	s := four(t, "convert = \"mp3-v9\"")
	sameTitle(s.src, "X", "Y")
	s.sync()
	s.swap("X", "Y")
	lock := "src/X/.jeeves/lock.toml"
	start, rest, _ := strings.Cut(s.src.read(lock), "hash = \"")
	_, end, _ := strings.Cut(rest, "\"")
	s.src.write(lock, start+"hash = \"flac-md5:"+
		s.src.distinct("src/X/t1.flac", 20)+"\""+end)

	// The manifest of X is the second, after W, so its files are made in 2.
	broken := s.broken("lame", `case "$*" in */staging/2/*) exit 1;; esac
exec $(which -a lame | sed -n 2p) "$@"`)
	out := s.run(broken, "", "sync", "--yes")
	assert.Equal(t, 1, out.code, "%s%s", out.stdout, out.stderr)
	assert.NotContains(t, out.stderr, "A/")
	assert.Contains(t, out.stdout, "synced 1 item")
	assert.SliceContains(t,
		s.dst.taglib("tags", "A/X/01. Same.mp3"), "ALBUM=X")

	s.sync()
	assert.Equal(t, 2, len(s.files())-2, "%v", s.files())
	s.settled()
}

func TestAnErroredItemKeepsItsCopyThoughItsFolderIsNew(t *testing.T) {
	t.Parallel()
	for name, broke := range map[string]string{
		"a file is missing": "src/Q/t1.flac", "no lockfile can be read": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := four(t, "")
			s.mv("src/X", "src/Q")
			s.remove("src/W")
			if broke != "" {
				assert.NoError(t, os.Remove(s.src.path(broke)))
			} else {
				s.src.write("src/Q/.jeeves/lock.toml", "nonsense")
			}
			out := s.jeeves("sync", "--yes")
			assert.Equal(t, 1, out.code)
			assert.SliceContains(t, s.files(), "A/X/01. T1.flac")
			assert.Contains(t, out.stderr, "warning: ")
			// Only one that could be it is held.
			assert.Equal(t, broke == "",
				slicesContains(s.files(), "A/W/01. T4.flac"), "%s", out.stdout)
		})
	}
}

func slicesContains(list []string, one string) bool {
	return strings.Contains("\n"+strings.Join(list, "\n")+"\n", "\n"+one+"\n")
}

func TestWhatCantBeReadIsAlwaysWarnedAbout(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	s.src.addAlbum("new/N", "A", "N", 9)
	assert.NoError(t, os.Chmod(s.src.path("new"), 0o000))
	t.Cleanup(func() { _ = os.Chmod(s.src.path("new"), 0o755) })
	for _, command := range []string{"status", "sync"} {
		out := s.run(nil, "", command)
		assert.Contains(t, out.stderr, "can't be read")
	}

	// Nor is something else with the same audio taken for it.
	assert.NoError(t, os.Chmod(s.src.path("new"), 0o755))
	s.sync()
	s.src.addAlbum("src/C", "A", "C", 9)
	assert.NoError(t, os.Chmod(s.src.path("new"), 0o000))
	out := s.jeeves("sync", "--yes")
	assert.SliceContains(t, s.files(), "A/N/01. T9.flac", "%s", out.stdout)
	assert.SliceContains(t, s.files(), "A/C/01. T9.flac")
	assert.NoError(t, os.Chmod(s.src.path("new"), 0o755))

	assert.NoError(t, os.Remove(s.src.path("new/N/.jeeves/lock.toml")))
	s.src.addAlbum("src/D", "A", "D", 9)
	s.remove("src/C")
	out = s.jeeves("sync", "--yes")
	assert.SliceContains(t, s.files(), "A/N/01. T9.flac", "%s", out.stdout)
}

func TestFilesChangedAfterTheReviewStay(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(synced){
		"of a removed item": func(s synced) { s.remove("src/X") },
		"of a moved item":   func(s synced) { s.rename("X", "X", "Q") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := four(t, "")
			change(s)
			out := s.approved(`printf mine > "$1/A/X/01. T1.flac"`)
			assert.Equal(t, 1, out.code, "%s", out.stdout)
			assert.Contains(t, out.stderr, "changed since it was read")
			assert.Equal(t, "mine", s.dst.read("A/X/01. T1.flac"))
		})
	}
}

func TestAnItemThatIsBackIsNotRemoved(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	s.mv("src/X", "away")
	assert.NoError(t, os.Rename(s.src.path("away"), s.src.path("../away")))
	out := s.dst.run(t, "JEEVES_RUN_AT=approved:mv '"+s.src.path("../away")+
		"' '"+s.src.path("src/X")+"'", "sync", "--yes")
	assert.Equal(t, 1, out.code, "%s", out.stdout)
	assert.SliceContains(t, s.files(), "A/X/01. T1.flac")
}

func TestNothingGoesWhereARemovalFailed(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	s.remove("src/X")
	s.rename("Y", "Y", "X")
	out := s.approved(`printf mine > "$1/A/X/01. T1.flac"`)
	assert.Equal(t, 1, out.code, "%s", out.stdout)
	assert.Equal(t, []string{"A/W/01. T4.flac", "A/X/01. T1.flac",
		"A/Y/01. T2.flac", "A/Z/01. T3.flac"}, s.files())
}

func TestASourceItemThatChangesAfterTheReviewIsNotWritten(t *testing.T) {
	t.Parallel()
	s := newSynced(t, archive(t), "")
	overrides := s.src.path("A/X/.jeeves/overrides.toml")
	out := s.dst.run(t, `JEEVES_RUN_AT=approved:printf '[item]\ngenre = "Jazz"\n' > '`+
		overrides+"'", "sync", "--yes")
	assert.Equal(t, 1, out.code, "%s", out.stdout)
	assert.Contains(t, out.stderr, "changed since it was read")
	assert.Equal(t, []string{"B/Y/01. T3.flac"}, s.files())
}

func TestAForeignFileInTheWayOfARenameKeepsTheCopy(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	s.dst.write("A/X/01. New.flac", "mine")
	s.src.write("src/X/.jeeves/overrides.toml",
		"[file.\"1-01\"]\ntitle = \"New\"\n")
	assert.Contains(t, s.fails(), "in the way")
	assert.SliceContains(t, s.files(), "A/X/01. T1.flac")
	assert.Equal(t, "mine", s.dst.read("A/X/01. New.flac"))
}

func TestWhatIsWrittenIsReadBack(t *testing.T) {
	t.Parallel()
	s := newSynced(t, archive(t), "")
	out := s.run([]string{
		`JEEVES_RUN_AT=written:metaflac --remove-all-tags "$1"`,
	}, "", "sync", "--yes")
	assert.Equal(t, 1, out.code, "%s", out.stdout)
	assert.Contains(t, out.stderr, "didn't read back")
	assert.Equal(t, []string(nil), s.files())
}

func TestALinkAsTheMarkerIsNotWrittenThrough(t *testing.T) {
	t.Parallel()
	s := newSynced(t, archive(t), "")
	s.dst.write("precious", "precious")
	assert.NoError(t, os.Symlink(
		s.dst.path("precious"), s.dst.path(".jeeves/syncing")))
	s.sync()
	assert.Equal(t, "precious", s.dst.read("precious"))
	assert.False(t, s.dst.exists(".jeeves/syncing"))
}

func TestBrokenManifests(t *testing.T) {
	t.Parallel()
	for name, broke := range map[string]func(s synced){
		"not clean": func(s synced) {
			s.dst.edit(".jeeves/manifest/1.toml",
				"path = 'A/W'", "path = 'A/../.jeeves/manifest'", 1)
		},
		"hidden": func(s synced) {
			s.dst.edit(".jeeves/manifest/1.toml",
				"path = 'A/W'", "path = 'A/.W'", 1)
		},
		"a copy": func(s synced) {
			s.dst.write(".jeeves/manifest/9.toml",
				s.dst.read(".jeeves/manifest/1.toml"))
		},
		"an odd number": func(s synced) {
			s.dst.write(".jeeves/manifest/01.toml",
				s.dst.read(".jeeves/manifest/1.toml"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := four(t, "")
			broke(s)
			out := s.jeeves("sync", "--yes")
			assert.Equal(t, 1, out.code)
			assert.Contains(t, out.stderr, ".toml")
			assert.NotContains(t, out.stdout, "remove")
			assert.Equal(t, 4, len(s.files()))
		})
	}
}

func TestAddedTagsAreTakenOff(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	run(t, "metaflac", "--set-tag=FOO=bar", s.dst.path("A/X/01. T1.flac"))
	assert.Contains(t, s.sync(), "A/X: change tags of 1 file")
	assert.NotContains(t,
		strings.Join(s.dst.tags("A/X/01. T1.flac"), " "), "FOO")
}

func TestIncludeAndExcludeThatMatchNothing(t *testing.T) {
	t.Parallel()
	s := newSynced(t, archive(t), "[sync]\ninclude = []")
	assert.Contains(t, s.fails(), "leave it out")
	s.dst.edit(".jeeves/library.toml", "include = []",
		"include = [\"A\", \"A/X/t1.flac\"]\nexclude = [\"B/Y/sub\"]", 1)
	out := s.jeeves("sync", "--yes")
	assert.Contains(t, out.stderr, "A/X/t1.flac")
	assert.Contains(t, out.stderr, "B/Y/sub")
}

func TestSyncTexts(t *testing.T) {
	t.Parallel()
	s := four(t, "convert = \"mp3-v9\"")
	s.dst.edit(".jeeves/library.toml",
		"convert = \"mp3-v9\"", "convert = \"mp3-v8\"", 1)
	out := s.run(nil, "", "sync", "--dry-run").stdout
	assert.Contains(t, out, "A/X: convert 1 file to mp3-v8\n")

	assert.NoError(t, os.Rename(s.dst.path("A"), s.dst.path("real")))
	assert.NoError(t, os.Symlink("real", s.dst.path("A")))
	err := s.run(nil, "", "sync", "--dry-run").stderr
	assert.Contains(t, err, "A/X")
	assert.NotContains(t, err, "/x\n")
}

func TestStatusOfAFolderCountsOnlyWhatIsThere(t *testing.T) {
	t.Parallel()
	s := newSynced(t, archive(t), "")
	s.sync()
	assert.NoError(t, os.Remove(s.src.path("A/X/t1.flac")))
	out := s.run(nil, "", "status", "B")
	assert.Equal(t, "1 item\n", out.stdout)
	assert.Equal(t, "", out.stderr)
	assert.Equal(t, 0, out.code)
	out = s.run(nil, "", "status", "A")
	assert.Equal(t, "1 item, 1 error\n", out.stdout)
	assert.Equal(t, 1, out.code)
	s.dst.write(".jeeves/manifest/9.toml", "nonsense")
	out = s.run(nil, "", "status", "B")
	assert.Contains(t, out.stderr, "9.toml")
}

func TestEncodersAreOnlyAskedForToConvert(t *testing.T) {
	t.Parallel()
	s := newSynced(t, archive(t), "convert = \"mp3-v9\"")
	none := withoutLame(t)
	out := s.run(none, "", "status")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	s.sync()
	out = s.run(none, "", "sync", "--yes")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	s.src.write("A/X/.jeeves/overrides.toml", "[item]\ngenre = \"Jazz\"\n")
	out = s.run(none, "", "sync", "--yes")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
}
