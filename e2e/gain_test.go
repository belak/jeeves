//go:build testhooks

package e2e

// ReplayGain: that values agree with rsgain, and when they are measured.

import (
	"fmt"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// untagged is a library with an album, "A/Name", of files without tags.
func untagged(t *testing.T, names []string, sounds []sound) library {
	t.Helper()
	l := newLibrary(t, music)
	l.add("A/Name", names, sounds)
	return l
}

// add writes an album and its lockfile.
func (l library) add(folder string, names []string, sounds []sound) {
	l.t.Helper()
	lock := "version = 1\nmetadata = \"musicbrainz:x\"\nfetched = 2026-12-24\n" +
		"[item]\nalbum = \"" + folder[2:] + "\"\nalbumartist = \"A\"\n"
	for i, name := range names {
		path := folder + "/" + name
		l.audio(path, sounds[i], i)
		lock += fmt.Sprintf("[file.\"1-%02d\"]\nname = \"%s\"\n"+
			"hash = \"%s\"\ntitle = \"%d\"\ndisc = 1\nnumber = %d\n",
			i+1, name, l.hash(path), i, i+1)
	}
	l.write(folder+"/.jeeves/lock.toml", lock)
	l.write(".jeeves/library.toml", strings.Replace(music, `file = "`,
		`file = "{{ title }}" #`, 1))
}

var mixedShapes = []sound{
	cd,
	cd.with(func(s *sound) { s.rate, s.bits, s.channels = 48_000, 24, 2 }),
	cd.with(func(s *sound) { s.rate, s.level = 96_000, 0.9 }),
	cd.with(func(s *sound) { s.bits, s.channels, s.level = 32, 6, 0.1 }),
	cd.with(func(s *sound) { s.seconds = 0.2 }),
	cd.with(func(s *sound) { s.level = 0 }),
}

func TestGainAgreesWithRsgain(t *testing.T) {
	t.Parallel()
	flacs := []string{
		"0.flac", "1.flac", "2.flac", "3.flac", "4.flac", "5.flac",
	}
	l := untagged(t, flacs, mixedShapes)
	l.add("A/MP3s", []string{"0.mp3", "1.mp3", "2.flac"},
		[]sound{cd, mixedShapes[1], cd})
	l.add("A/One", []string{"0.flac"}, []sound{cd})
	l.fix(".")
	l.assertGains("A/Name", true, flacs...)
	l.assertGains("A/MP3s", true, "0.mp3", "1.mp3", "2.flac")
	l.assertGains("A/One", true, "0.flac")
	short := l.gains("A/Name/4.flac")
	assert.Equal(t, "0.00 dB", short["TRACK_GAIN"])
	assert.Equal(t, "0.000000", short["TRACK_PEAK"])
}

var pair = []sound{cd, cd.with(func(s *sound) { s.level = 0.05 })}

var two = []string{"0.flac", "1.flac"}

func TestTrackGainLeavesOutAlbumValues(t *testing.T) {
	t.Parallel()
	l := untagged(t, two, pair)
	env, runs := counting(t, "rsgain")
	cache := ownCache(t)
	out, err := l.jeevesEnv([]string{env, cache}, "fix", "--yes")
	assert.NoError(t, err, "%s", out)
	l.write("A/Name/.jeeves/overrides.toml", "[normalize]\ngain = \"track\"\n")
	out, err = l.jeevesEnv([]string{env, cache}, "fix", "--yes")
	assert.NoError(t, err, "%s", out)
	for _, name := range []string{"album_gain", "album_peak"} {
		assert.Contains(t, out, "\n  "+name+":\n    - ")
	}
	assert.Contains(t, out, "\n2 changes\n")
	assert.Equal(t, 1, len(runs()), "%v", runs())
	l.assertGains("A/Name", false, two...)
	l.assertSettled()
}

func TestRemovingATrackChangesTheAlbum(t *testing.T) {
	t.Parallel()
	// The quieter one is loud enough to count.
	l := untagged(t, two, []sound{cd, cd.with(func(s *sound) { s.level = 0.2 })})
	l.fix(".")
	before := l.gains("A/Name/0.flac")
	out := l.jeeves("rm", "--yes", "A/Name/1.flac")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Contains(t, l.jeeves("status").stdout, "1 out of date")
	l.fix(".")
	l.assertGains("A/Name", true, "0.flac")
	after := l.gains("A/Name/0.flac")
	assert.Equal(t, before["TRACK_GAIN"], after["TRACK_GAIN"])
	assert.NotEqual(t, before["ALBUM_GAIN"], after["ALBUM_GAIN"])
}

func TestOnlyNewAudioIsMeasured(t *testing.T) {
	t.Parallel()
	l := untagged(t, []string{"0.flac", "1.mp3"}, pair)
	env, runs := counting(t, "rsgain")
	environment := []string{env, ownCache(t)}
	works := func(args ...string) string {
		out, err := l.jeevesEnv(environment, args...)
		assert.NoError(t, err, "%s", out)
		return out
	}
	// A dry run fills the cache too.
	works("fix", "--dry-run")
	works("fix", "--yes")
	works("status")
	assert.Equal(t, 1, len(runs()), "%v", runs())
	for _, name := range []string{"0.flac", "1.mp3"} {
		l.setTags("A/Name/"+name, []tag{{"ALBUM", "Other"}})
	}
	works("fix", "--yes")
	assert.Equal(t, 1, len(runs()), "a retag isn't new audio")

	// The same samples played faster have the same MD5, but sound different.
	for _, rate := range []int{44_100, 88_200} {
		l.add("A/Other", []string{"0.flac"}, []sound{cd})
		long := cd.with(func(s *sound) { s.seconds = 1.5 })
		l.raw("A/Other/0.flac", long.data(7), rate)
		l.correctHash("A/Other")
		works("fix", "--yes")
		l.assertGains("A/Other", true, "0.flac")
	}
}

func TestDamageAndFilesThatCannotBeDecoded(t *testing.T) {
	t.Parallel()
	l := untagged(t, two, pair)
	l.add("A/Good", []string{"0.flac"},
		[]sound{cd.with(func(s *sound) { s.level = 0.6 })})
	l.fix(".")
	path := "A/Name/1.flac"
	whole := l.read(path)
	// The MD5 in the header is all that is read once a file is measured.
	l.write(path, whole[:len(whole)-1000])
	l.assertSettled()

	for _, damaged := range []string{
		whole[:len(whole)-1000],
		whole[:len(whole)-1000] + "\xff\x00\xff" + whole[len(whole)-997:],
	} {
		l.write(path, damaged)
		before := snapshot(t, l.root)
		cache := ownCache(t)
		for _, args := range [][]string{{"status"}, {"fix", "--yes"}} {
			out, err := l.jeevesEnv([]string{cache}, args...)
			assert.Error(t, err)
			assert.Contains(t, out, "1.flac: the audio is damaged")
			assert.NotContains(t, out, "change to")
		}
		assert.Equal(t, before, snapshot(t, l.root))
	}
}

func TestAnAlbumThatCannotBeMeasured(t *testing.T) {
	t.Parallel()
	const want = "every track is silent, nearly silent, or shorter than 400 ms"
	quiet := []sound{
		cd.with(func(s *sound) { s.level = 0 }),
		cd.with(func(s *sound) { s.level = 0.0001 }),
		cd.with(func(s *sound) { s.seconds = 0.2 }),
	}
	l := untagged(t, []string{"0.flac", "1.flac", "2.flac"}, quiet)
	cache := ownCache(t)
	// Failures aren't cached, so both times measure.
	for range 2 {
		out, err := l.jeevesEnv([]string{cache}, "status")
		assert.Error(t, err)
		assert.Contains(t, out, "error: A/Name: "+want)
	}
	l.write("A/Name/.jeeves/overrides.toml", "[normalize]\ngain = \"track\"\n")
	out, err := l.jeevesEnv([]string{cache}, "status")
	assert.Error(t, err)
	assert.Contains(t, out, want)

	// One that can be heard is enough.
	l.add("A/Name", []string{"0.flac", "1.flac", "2.flac", "3.flac"},
		append(quiet, cd))
	l.write("A/Name/.jeeves/overrides.toml", "")
	l.fix(".")
	l.assertGains("A/Name", true, "0.flac", "1.flac", "2.flac", "3.flac")

	// An import says so before the review.
	l.audio("../rip/x.wav", quiet[1], 1)
	l.setTags("../rip/x.wav", named(1))
	got := l.jeeves(keepImport...)
	assert.Equal(t, 1, got.code)
	assert.Contains(t, got.stderr, want)
	assert.Equal(t, "", got.stdout)
}

func TestRsgainThatDoesNotWork(t *testing.T) {
	t.Parallel()
	const header = `printf 'Filename\tLoudness (LUFS)\tGain (dB)\tPeak\t\n'; `
	const row = `printf '%s\t-12\t-6\t0.5\n' `
	l := untagged(t, two, pair)
	l.audio("../rip/x.flac", cd, 9)
	l.setTags("../rip/x.flac", named(1))
	before := snapshot(t, l.root)
	for name, c := range map[string]struct{ script, want string }{
		"failing": {"echo oh no >&2; exit 3",
			"rsgain failed: exit status 3: oh no"},
		"killed":   {"kill -9 $$", "rsgain was stopped"},
		"silent":   {"exit 0", "rsgain printed something unexpected"},
		"nonsense": {"echo nonsense", "rsgain printed something unexpected"},
		"a file left out": {header + row + "Album",
			"couldn't measure it"},
		"no album": {header + row + "0.flac; " + row + "1.flac",
			"rsgain printed something unexpected"},
		"a gain that is no number": {
			header + `printf '0.flac\t-1\tnan\t0.5\n1.flac\t-1\t1\t0.5\n` +
				`Album\t-1\t1\t0.5\n'`,
			"rsgain printed something unexpected"},
		"missing": {"", "can't run rsgain: "},
	} {
		folder := t.TempDir()
		if c.script != "" {
			folder = fake(t, "rsgain", c.script)
		}
		real := map[string]string{}
		for _, program := range []string{"flac", "metaflac", "sh", "printf"} {
			real[program] = link(t, folder, program)
		}
		env := []string{"PATH=" + folder, ownCache(t)}
		for _, args := range [][]string{{"fix", "--yes"}, keepImport} {
			out, err := l.jeevesEnv(env, args...)
			assert.Error(t, err, "%s: %s", name, out)
			assert.Contains(t, out, c.want, "%s %v", name, args)
			assert.Equal(t, before, snapshot(t, l.root), "%s", name)
		}
	}
	// Nothing that is cached needs it.
	cache := ownCache(t)
	out, err := l.jeevesEnv([]string{cache}, "fix", "--yes")
	assert.NoError(t, err, "%s", out)
	folder := t.TempDir()
	link(t, folder, "flac")
	link(t, folder, "metaflac")
	out, err = l.jeevesEnv([]string{cache, "PATH=" + folder}, "status")
	assert.NoError(t, err, "%s", out)
	assert.Equal(t, "1 item\n", out)
}

func TestSurroundAndChannelMasksAgreeWithRsgain(t *testing.T) {
	t.Parallel()
	l := newLibrary(t, music)
	albums := map[string][]string{}
	for _, c := range []struct {
		channels int
		mask     string
	}{
		{3, ""}, {6, ""}, {8, ""}, {2, "0x0030"}, {4, "0x0107"}, {6, "0x060F"},
	} {
		folder := fmt.Sprintf("A/%d%s", c.channels, c.mask)
		s := cd.with(func(s *sound) { s.channels = c.channels })
		names := []string{"0.flac", "1.flac"}
		l.add(folder, names, []sound{s, s})
		if c.mask != "" {
			for _, name := range names {
				run(t, "metaflac",
					"--set-tag=WAVEFORMATEXTENSIBLE_CHANNEL_MASK="+c.mask,
					l.path(folder+"/"+name))
			}
		}
		albums[folder] = names
	}
	l.fix(".")
	for folder, names := range albums {
		l.assertGains(folder, true, names...)
	}
}

func TestJoinedMP3sAgreeWithRsgain(t *testing.T) {
	t.Parallel()
	l := newLibrary(t, music)
	part := func(level float64, channels int) string {
		s := cd.with(func(s *sound) { s.level, s.channels = level, channels })
		l.audio("../part.mp3", s, 0)
		return l.read("../part.mp3")
	}
	quiet, loud, mono := part(0.05, 2), part(0.5, 2), part(0.5, 1)
	names := []string{"0.mp3", "1.mp3"}
	l.add("A/Joined", names, []sound{cd, cd})
	old := []string{l.hash("A/Joined/0.mp3"), l.hash("A/Joined/1.mp3")}
	// Only what has the channels of the first part counts.
	for i, joined := range []string{quiet + loud, quiet + mono} {
		path := "A/Joined/" + names[i]
		l.write(path, joined)
		l.edit("A/Joined/.jeeves/lock.toml", old[i], l.hash(path), 1)
	}
	l.fix(".")
	l.assertGains("A/Joined", true, names...)
}

func TestAFlacWithoutAudio(t *testing.T) {
	t.Parallel()
	l := untagged(t, []string{"0.flac", "1.flac"}, []sound{cd, cd})
	old := l.hash("A/Name/1.flac")
	l.raw("A/Name/1.flac", nil, cd.rate)
	l.edit("A/Name/.jeeves/lock.toml", old, l.hash("A/Name/1.flac"), 1)
	// It counts as too short.
	l.fix(".")
	assert.Equal(t, "0.00 dB", l.gains("A/Name/1.flac")["TRACK_GAIN"])
}

func TestEditMeasuresAfterSaving(t *testing.T) {
	t.Parallel()
	l := untagged(t, []string{"0.flac"}, []sound{cd})
	l.write("A/Name/.jeeves/overrides.toml", "[normalize]\ngain = \"track\"\n")
	l.fix(".")
	l.assertGains("A/Name", false, "0.flac")
	l.edited(`printf '[normalize]\ngain = "album"\n' > "$1"`,
		"--yes", "A/Name")
	l.assertGains("A/Name", true, "0.flac")
}
