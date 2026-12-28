//go:build testhooks

package e2e

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
)

func TestASearchHitThatCantBeLookedUpIsLeftOut(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]answer{
		"gone":              {404, "{}"},
		"not a release":     {200, "{}"},
		"no positions":      {200, `{"id": "` + otherID + `", "media": [{}]}`},
		"the server is ill": {500, "{}"},
	} {
		l, s := newLibrary(t, music), newServer(t)
		tags := []tag{{"ALBUM", "x"}}
		l.flac("../rip/01. a.flac", 1, tags)
		l.flac("../rip/02. b.flac", 2, tags)
		s.lookups[otherID] = c
		out := s.typed(l, "", "\n", "import", "../rip")
		if c.status == 500 {
			assert.Contains(t, out, "the server answered 500", "%s", name)
			assert.Contains(t, out, "found nothing", "%s", name)
			continue
		}
		assert.NotContains(t, out, "error:", "%s", name)
		assert.Contains(t, out,
			"  1. Test Release | The Band & Guest | 2001", "%s", name)
		assert.NotContains(t, out, "  2. ", "%s", name)
	}
}

func TestAMergedReleaseKeepsItsNewID(t *testing.T) {
	t.Parallel()
	l, s := rip(t), newServer(t)
	const old = "99999999-2222-3333-4444-555555555555"
	s.merged[old] = releaseID
	out := s.run(l, "import", "--yes", "--metadata", old, "../rip")
	assert.Contains(t, out, "musicbrainz:"+releaseID+"\n")
	assert.Contains(t, l.read(target+"/.jeeves/lock.toml"),
		`metadata = 'musicbrainz:`+releaseID+`'`)
}

// Each of these stands between the user and a damaged copy.
func TestWhatGoesWrongWhileCopyingIsNoticed(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	const flac = `case "$1" in *"1.02. Second.flac") `
	// Flips a byte near the end, in the audio.
	const damage = `python3 -I -c 'import sys
p=sys.argv[1]; d=bytearray(open(p,"rb").read()); d[-20]^=255
open(p,"wb").write(d)' "$1"`
	for name, c := range map[string]struct{ point, command, want string }{
		"a copy that reads back wrong": {"written",
			`case "$1" in *rip.log) echo x >> "$1";; esac`,
			"didn't read back as written"},
		"input that changes while copied": {"copying",
			`case "$1" in *rip.log) echo x >> "$1";; esac`,
			"changed since it was read"},
		"a damaged copy": {"copied", flac + damage + `;; esac`,
			"the audio is damaged"},
		"a copy with another tag": {"copied",
			flac + `metaflac --set-tag=GENRE=x "$1";; esac`,
			"changed since it was read"},
		"a copy with another extra": {"copied",
			flac + `metaflac --set-tag=MOOD=x "$1";; esac`,
			"changed since it was read"},
		"a copy with other audio": {"copied",
			flac + `cp ../rip/CD2/01.\ third.flac "$1";; esac`,
			"changed since it was read"},
		"a staged file that isn't settled": {"staged",
			`metaflac --set-tag=GENRE=x "$1/1.01. First.flac"`,
			"isn't what the review showed"},
		"a staged item that isn't what was approved": {"staged",
			`metaflac --set-tag=GENRE=x "$1"/*.flac &&
			sed -i.bak 's/^\[item\]$/[item]\ngenre = "x"/' "$1/.jeeves/lock.toml" &&
			rm "$1/.jeeves/lock.toml.bak"`,
			"isn't what the review showed"},
		"a target taken at the last moment": {"moving", `echo x > "$1"`,
			"the folder it needs already exists"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := rip(t)
			cmd := s.command(l, importRip...)
			cmd.Env = append(cmd.Env, "JEEVES_RUN_AT="+c.point+":"+c.command)
			out, err := cmd.CombinedOutput()
			assert.Error(t, err, "%s", out)
			assert.Contains(t, string(out), c.want)
			assert.False(t, l.exists(target+"/.jeeves"), "%s", out)
			assert.False(t, l.exists(".jeeves/import"), "%s", out)
		})
	}
}

func TestARunOnlyRemovesItsOwnStaging(t *testing.T) {
	t.Parallel()
	l, s := rip(t), newServer(t)
	cmd := s.command(l, importRip...)
	// Something else takes the name once the item has moved.
	cmd.Env = append(cmd.Env,
		`JEEVES_RUN_AT=moved:mkdir "$1" && echo x > "$1/theirs"`)
	out, err := cmd.CombinedOutput()
	assert.NoError(t, err, "%s", out)
	theirs, err := filepath.Glob(l.path(".jeeves/import/*/theirs"))
	assert.NoError(t, err)
	assert.Equal(t, 1, len(theirs), "%s", out)

	// The item's folder is like any other.
	mode := func(path string) os.FileMode {
		info, err := os.Stat(l.path(path))
		assert.NoError(t, err)
		return info.Mode()
	}
	assert.Equal(t, mode("The Band & Guest"), mode(target))
}

func TestOtherFilesKeepTheirTimes(t *testing.T) {
	t.Parallel()
	l, s := rip(t), newServer(t)
	then := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	assert.NoError(t, os.Chtimes(l.path("../rip/CD1/rip.log"), then, then))
	s.run(l, importRip...)
	info, err := os.Stat(l.path(target + "/CD1/rip.log"))
	assert.NoError(t, err)
	assert.True(t, info.ModTime().Equal(then), "%s", info.ModTime())
}
