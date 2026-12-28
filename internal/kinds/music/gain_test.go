//go:build testhooks

package music_test

// ReplayGain: that values agree with rsgain, and when they are measured.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/audiotest"
)

type sound = audiotest.Sound

var cd = audiotest.CD

// encoded is a sound in a file of this kind, without tags.
func encoded(t *testing.T, ext string, s sound, seed int) string {
	t.Helper()
	if ext == "wav" {
		return string(s.WAV(seed))
	}
	return once(t, fmt.Sprintf("%+v %d.%s", s, seed, ext), func(path string) {
		wav := path + ".wav"
		assert.NoError(t, os.WriteFile(wav, s.WAV(seed), 0o600))
		args := []string{"--silent", "--lax", "-0", "-o", path, wav}
		switch ext {
		case "flac":
			program(t, "flac", args...)
		case "mp3":
			mode := "j"
			if s.Channels == 1 {
				mode = "m"
			}
			program(t, "lame", "--silent", "-V5", "-m", mode, wav, path)
		default: // an AIFF, or an AIFC with this kind of audio
			between := path + ".flac"
			program(t, "flac", "--silent", "--lax", "-0", "-o", between, wav)
			format := map[string]string{"aiff": "aiff", "aifc": "aiff-c-sowt",
				"none.aifc": "aiff-c-none"}[ext]
			program(t, "flac", "--silent", "-d", "--force-"+format+"-format",
				"-o", path, between)
		}
	})
}

// raw is a FLAC of these 16-bit mono samples at a rate.
func raw(t *testing.T, data []byte, rate int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "raw")
	assert.NoError(t, os.WriteFile(path, data, 0o600))
	program(t, "flac", "--silent", "--force-raw-format", "--sign=signed",
		"--endian=little", "--channels=1", "--bps=16",
		fmt.Sprintf("--sample-rate=%d", rate), "-o", path+".flac", path)
	content, err := os.ReadFile(path + ".flac")
	assert.NoError(t, err)
	return string(content)
}

// gains are a file's ReplayGain tags.
func (l library) gains(path string) map[string]string {
	l.t.Helper()
	out := map[string]string{}
	for name, values := range l.tags(path) {
		if rest, ok := strings.CutPrefix(name, "REPLAYGAIN_"); ok {
			out[rest] = strings.Join(values, "/")
		}
	}
	return out
}

// assertGains compares the tags of the item's files with what rsgain says.
func (l library) assertGains(album bool) {
	l.t.Helper()
	var names []string
	for _, pattern := range []string{"*.flac", "*.mp3"} {
		found, err := filepath.Glob(l.path(item + "/" + pattern))
		assert.NoError(l.t, err)
		names = append(names, found...)
	}
	out, err := exec.Command("rsgain", append([]string{"custom", "--album",
		"--tagmode=s", "--loudness=-18", "--output", "--quiet", "--"},
		names...)...).Output()
	assert.NoError(l.t, err)
	rows := strings.Split(strings.TrimSpace(string(out)), "\n")[1:]
	assert.Equal(l.t, len(names)+1, len(rows), "%s", out)
	want := map[string]string{}
	add := func(kind, row string) {
		columns := strings.Split(row, "\t")
		want[kind+"_GAIN"], want[kind+"_PEAK"] = columns[2]+" dB", columns[3]
	}
	if album {
		add("ALBUM", rows[len(names)])
	}
	for i, name := range names {
		add("TRACK", rows[i])
		assert.Equal(l.t, want, l.gains(item+"/"+filepath.Base(name)), "%s", name)
	}
}

func TestGainAgreesWithRsgain(t *testing.T) {
	t.Parallel()
	shaped := func(channels int) sound {
		return cd.With(func(s *sound) { s.Channels = channels })
	}
	stereo := cd.With(func(s *sound) { s.Rate, s.Bits, s.Channels = 48_000, 24, 2 })
	quiet := cd.With(func(s *sound) { s.Level = 0.05 })
	short := cd.With(func(s *sound) { s.Seconds = 0.2 })
	silent := cd.With(func(s *sound) { s.Level = 0 })
	joined := func(first, second sound) string {
		return encoded(t, "mp3", first, 0) + encoded(t, "mp3", second, 0)
	}
	flacs := func(sounds ...sound) []string {
		var out []string
		for i, s := range sounds {
			out = append(out, encoded(t, "flac", s, i))
		}
		return out
	}
	for name, c := range map[string]struct {
		files []string
		mask  string // of channels
	}{
		"mixed shapes": {files: flacs(cd, stereo,
			cd.With(func(s *sound) { s.Rate, s.Level = 96_000, 0.9 }),
			cd.With(func(s *sound) { s.Bits, s.Channels, s.Level = 32, 6, 0.1 }),
			short, silent)},
		"MP3s": {files: []string{encoded(t, "mp3", cd, 0),
			encoded(t, "mp3", stereo, 1), encoded(t, "flac", cd, 2)}},
		"one":     {files: flacs(cd)},
		"three":   {files: flacs(shaped(3), shaped(3))},
		"six":     {files: flacs(shaped(6), shaped(6))},
		"eight":   {files: flacs(shaped(8), shaped(8))},
		"0x0030":  {flacs(shaped(2), shaped(2)), "0x0030"},
		"0x0107":  {flacs(shaped(4), shaped(4)), "0x0107"},
		"0x060F":  {flacs(shaped(6), shaped(6)), "0x060F"},
		"nothing": {files: []string{encoded(t, "flac", cd, 0), raw(t, nil, 44_100)}},
		"one that can be heard": {files: flacs(silent,
			cd.With(func(s *sound) { s.Level = 0.0001 }), short, cd)},
		// Only what has the channels of the first part counts.
		"joined MP3s": {files: []string{joined(quiet, cd), joined(quiet, stereo)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLibrary(t)
			l.album(c.files...)
			if c.mask != "" {
				for i := range c.files {
					program(t, "metaflac",
						"--set-tag=WAVEFORMATEXTENSIBLE_CHANNEL_MASK="+c.mask,
						l.path(fmt.Sprintf("%s/0%d. T%d.flac", item, i+1, i+1)))
				}
			}
			l.fix()
			l.assertGains(true)
		})
	}
}

func TestTheGainOfAnAlbum(t *testing.T) {
	t.Parallel()
	l := newLibrary(t)
	l.album(encoded(t, "flac", cd, 0), encoded(t, "flac",
		cd.With(func(s *sound) { s.Level = 0.2 }), 1))
	l.fix()
	before := l.gains(oneFLAC)

	l.override("[normalize]\ngain = \"track\"\n")
	screen := l.review()
	assert.Contains(t, screen, "\n  album_gain:\n    - ")
	assert.Contains(t, screen, "\n  album_peak:\n    - ")
	assert.Contains(t, screen, "\n2 changes\n")
	l.fix()
	l.assertGains(false)

	// Without the quieter track, the album is another.
	l.override("")
	removal, err := l.open().Removal(item, []string{"02. T2.flac"})
	assert.NoError(t, err)
	_, err = removal.Run()
	assert.NoError(t, err)
	l.fix()
	l.assertGains(true)
	after := l.gains(oneFLAC)
	assert.Equal(t, before["TRACK_GAIN"], after["TRACK_GAIN"])
	assert.NotEqual(t, before["ALBUM_GAIN"], after["ALBUM_GAIN"])
}

func TestAlbumsThatCannotBeMeasured(t *testing.T) {
	t.Parallel()
	const silent = "every track is silent, nearly silent, or shorter than 400 ms"
	quiet := []string{
		encoded(t, "flac", cd.With(func(s *sound) { s.Level = 0 }), 0),
		encoded(t, "flac", cd.With(func(s *sound) { s.Level = 0.0001 }), 1),
		encoded(t, "flac", cd.With(func(s *sound) { s.Seconds = 0.2 }), 2),
	}
	whole := encoded(t, "flac", cd, 21)
	middle := len(whole) - 1000
	for name, c := range map[string]struct {
		files []string
		want  string
	}{
		"silent":  {quiet, silent},
		"cut":     {[]string{whole[:middle]}, "T1.flac: the audio is damaged"},
		"damaged": {[]string{whole[:middle] + "\xff\x00\xff" + whole[middle+3:]}, "T1.flac: the audio is damaged"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLibrary(t)
			l.album(c.files...)
			l.assertRefused(c.want)
			// Failures aren't cached.
			l.override("[normalize]\ngain = \"track\"\n")
			l.assertRefused(c.want)
		})
	}
	// An import says so before the review.
	l := newLibrary(t)
	l.write("../rip/1.flac", quiet[1])
	name(t, l.path("../rip/1.flac"), 1)
	l.refusesImport(choice{}, silent)
}

// It can't be parallel, since it has programs and a cache of its own.
func TestOnlyNewAudioIsMeasured(t *testing.T) {
	real, err := exec.LookPath("rsgain")
	assert.NoError(t, err)
	notes := filepath.Join(t.TempDir(), "runs")
	replace(t, "rsgain", `echo run >> '`+notes+`'; exec `+real+` "$@"`)
	runs := func() int {
		content, _ := os.ReadFile(notes)
		return strings.Count(string(content), "\n")
	}
	l := newLibrary(t)
	l.album(encoded(t, "flac", cd, 0), encoded(t, "mp3", cd, 1))
	l.review()
	l.fix()
	assert.Equal(t, 1, runs())
	for i, path := range []string{oneFLAC, twoMP3} {
		name(t, l.path(path), i+7)
	}
	l.fix()
	assert.Equal(t, 1, runs(), "a retag isn't new audio")

	// The same samples played faster have the same MD5, but sound different.
	long := cd.With(func(s *sound) { s.Seconds = 1.5 })
	for _, rate := range []int{44_100, 88_200} {
		l.remove(item)
		l.album(raw(t, long.Data(7), rate))
		before := runs()
		l.fix()
		assert.Equal(t, before+1, runs(), "%d", rate)
		l.assertGains(true) // runs it too
	}
}
