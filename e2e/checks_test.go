//go:build testhooks

package e2e

import (
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
)

// longMP3 writes ten seconds of noise, which takes a varying bitrate.
func (l library) longMP3(path string, channels int, args ...string) {
	l.t.Helper()
	l.write(path, "")
	full := l.path(path)
	var pcm []byte
	seed := uint32(1)
	for i := range 441_000 * channels {
		seed = seed*1_103_515_245 + 12_345
		// Quieter in places, so that VBR has something to vary.
		sample := int16(seed>>16) / int16(1+i/100_000%4*20)
		pcm = binary.LittleEndian.AppendUint16(pcm, uint16(sample))
	}
	raw := full + ".pcm"
	assert.NoError(l.t, os.WriteFile(raw, pcm, 0o644))
	mode := "j"
	if channels == 1 {
		mode = "m"
	}
	args = append([]string{"--silent", "-r", "--signed", "--little-endian",
		"-s", "44.1", "-m", mode}, args...)
	run(l.t, "lame", append(args, raw, full)...)
	assert.NoError(l.t, os.Remove(raw))
}

func (l library) cutInHalf(path string) {
	l.t.Helper()
	content := l.read(path)
	l.write(path, content[:len(content)/2])
}

func TestACutMP3IsWarnedAbout(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	const path = "../rip/01. x.mp3"
	const warning = "warning: 01. x.mp3 may be cut off: it says it is 0:10 " +
		"long, but only 0:05 can be decoded\n"
	for name, c := range map[string]struct {
		channels int
		args     []string
		cut      bool
	}{
		"cbr cut":        {2, []string{"-b", "192"}, true},
		"vbr cut":        {2, []string{"-V", "4"}, true},
		"whole":          {2, []string{"-V", "4"}, false},
		"mono":           {1, []string{"-V", "4"}, false},
		"no Info header": {2, []string{"-b", "128", "-t"}, false},
	} {
		l := newLibrary(t, music)
		l.longMP3(path, c.channels, c.args...)
		if c.cut {
			l.cutInHalf(path)
		}
		out := s.run(l, "import", "--dry-run", "--metadata", otherID, "../rip")
		length := "0:10"
		if c.cut {
			length = "0:05"
			assert.Contains(t, out, warning, "%s", name)
		} else {
			assert.NotContains(t, out, "cut off", "%s", name)
		}
		// What can be decoded is what is compared with the release.
		assert.Contains(t, out, "1-01 is "+length+" long", "%s", name)
	}
}

// onlyPrograms is a PATH with a flac, and a lame that runs these commands.
func onlyPrograms(t *testing.T, lame string) string {
	t.Helper()
	folder := t.TempDir()
	flac, err := exec.LookPath("flac")
	assert.NoError(t, err)
	assert.NoError(t, os.Symlink(flac, filepath.Join(folder, "flac")))
	if lame != "" {
		assert.NoError(t, os.WriteFile(filepath.Join(folder, "lame"),
			[]byte("#!/bin/sh\n"+lame+"\n"), 0o755))
	}
	return folder
}

func TestImportNeedsLameForMP3s(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	for name, c := range map[string]struct{ lame, want string }{
		"missing": {"", "can't run lame: "},
		"failing": {
			"echo oh no >&2; exit 3", "lame failed: exit status 3: oh no",
		},
	} {
		l := newLibrary(t, music)
		l.mp3("../rip/01. x.mp3", 1)
		cmd := s.command(l, "import", "--yes", "--metadata", otherID, "../rip")
		cmd.Env = append(cmd.Env, "PATH="+onlyPrograms(t, c.lame))
		out, err := cmd.CombinedOutput()
		assert.Error(t, err, "%s", name)
		assert.Contains(t, string(out), c.want, "%s", name)
		assert.Equal(t,
			[]string{".jeeves/library.toml"}, l.contents(), "%s", name)
	}
	// Only import decodes MP3s.
	l := newLibrary(t, music)
	l.mp3("../rip/01. x.mp3", 1)
	s.run(l, "import", "--yes", "--metadata", otherID, "../rip")
	out, err := l.jeevesEnv(
		[]string{"PATH=" + onlyPrograms(t, "exit 3")}, "fix", "--yes")
	assert.NoError(t, err, "%s", out)
}

func TestAPositionThatDisagreesWithTheRecording(t *testing.T) {
	t.Parallel()
	l, s := newLibrary(t, music), newServer(t)
	l.flac("../rip/a.flac", 1, []tag{{"MUSICBRAINZ_RELEASETRACKID", "rt-3"}})
	l.flac("../rip/b.flac", 2, []tag{
		{"MUSICBRAINZ_TRACKID", "rec-3"}, {"TRACKNUMBER", "1"},
	})
	out := s.run(l, "import", "--dry-run", "--metadata", releaseID, "../rip")
	assert.Contains(t, out, "warning: b.flac is matched to 1-01 by its "+
		"position, but has the recording of 2-01\n")
	assert.NotContains(t, out, "warning: a.flac")
}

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
