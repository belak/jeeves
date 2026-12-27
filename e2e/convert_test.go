package e2e

// Converting WAV and AIFF files, and compressing FLACs, on import: that every
// sample arrives, and that nothing is left when it goes wrong.

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// assertHolds checks that a FLAC holds exactly this audio.
func (l library) assertHolds(path string, s sound, seed int) {
	l.t.Helper()
	got := run(l.t, "metaflac", "--show-sample-rate", "--show-bps",
		"--show-channels", "--show-total-samples", "--show-md5sum",
		l.path(path))
	want := fmt.Sprintf("%d\n%d\n%d\n%d\n%s\n", s.rate, s.bits, s.channels,
		int(float64(s.rate)*s.seconds), s.md5(seed))
	assert.Equal(l.t, want, got, "%s", path)
	run(l.t, "flac", "--test", "--silent", l.path(path))
}

// shapes are every depth with every number of channels, and every rate.
func shapes() []sound {
	var out []sound
	rates := []int{44_100, 96_000, 192_000}
	for i, bits := range []int{8, 12, 16, 20, 24, 32} {
		for j, channels := range []int{1, 2, 6} {
			out = append(out, sound{rate: rates[(i+j)%3], bits: bits,
				channels: channels, seconds: 0.45, level: 0.5})
		}
	}
	return out
}

func TestEveryShapeIsKeptExactly(t *testing.T) {
	t.Parallel()
	l := newLibrary(t, music)
	all := shapes()
	extensions := []string{"wav", "aiff", "flac"}
	n := 0
	for i, s := range all {
		// Each format gets every depth and number of channels.
		ext := extensions[(i+i/3)%3]
		for _, extra := range []string{ext, extensions[(i+i/3+1)%3]} {
			// flac can't tell which speakers more than two are for.
			if extra == "aiff" && s.channels > 2 {
				extra = "wav"
			}
			n++
			path := fmt.Sprintf("../rip/%02d.%s", n, extra)
			l.audio(path, s, i)
			l.setTags(path, named(n))
		}
	}
	// The other names that these formats have.
	other := []string{"aif", "aifc", "wave", "BWF"}
	for i, ext := range other {
		n++
		path := fmt.Sprintf("../rip/%02d.%s", n, ext)
		l.audio(path, cd, i)
		l.setTags(path, named(n))
	}
	before := l.input()
	out := l.jeeves(keepImport...)
	assert.Equal(t, 0, out.code, "%s%s", out.stdout, out.stderr)
	assert.Contains(t, out.stdout, "files will be converted to FLAC\n")
	assert.Contains(t, out.stdout, "files will be recompressed\n")
	assert.Equal(t, before, l.input(), "the input is left alone")

	n = 0
	for i, s := range all {
		for range 2 {
			n++
			l.assertHolds(imported1(n), s, i)
		}
	}
	for i := range other {
		n++
		l.assertHolds(imported1(n), cd, i)
	}
	assert.Equal(t, n+2, len(snapshot(t, l.path("A/Album")))) // with .jeeves
	// Measured before converting, and the same as measured afterwards.
	assert.NoError(t, os.RemoveAll(l.path("../cache")))
	got, err := l.jeevesEnv([]string{ownCache(t)}, "status")
	assert.NoError(t, err, "%s", got)
	assert.Equal(t, "1 item\n", got)
}

// frames is the audio of a FLAC, which follows its metadata.
func frames(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	assert.NoError(t, err)
	at := 4
	for {
		size := int(binary.BigEndian.Uint32(data[at:]) & 0xffffff)
		last := data[at]&0x80 != 0
		at += 4 + size
		if last {
			return string(data[at:])
		}
	}
}

func TestFlacsAreEncodedAsFlacWouldAndKept(t *testing.T) {
	t.Parallel()
	l := newLibrary(t, music)
	l.audio("../rip/1.flac", cd, 1)
	l.setTags("../rip/1.flac", named(1))
	// Better than the best standard level.
	l.audio("../x.wav", cd, 2)
	run(t, "flac", "--silent", "-8", "-e", "-p", "-l", "32", "--lax",
		"-o", l.path("../rip/2.flac"), l.path("../x.wav"))
	l.setTags("../rip/2.flac", named(2))
	l.mp3("../rip/3.mp3", 3)
	l.setTags("../rip/3.mp3", named(3))
	l.audio("../y.wav", cd, 1)
	run(t, "flac", "--silent", "-8", "-o", l.path("../best1.flac"),
		l.path("../y.wav"))
	run(t, "flac", "--silent", "-8", "-o", l.path("../best2.flac"),
		l.path("../x.wav"))

	out := l.jeeves("import", "--dry-run", "--keep-tags", "../rip")
	assert.Contains(t, out.stdout, "\n2 files will be recompressed\n")
	assert.NotContains(t, out.stdout, "converted")

	out = l.jeeves(keepImport...)
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Contains(t, out.stdout, "imported A/Album\nsaved ")
	for i, best := range []string{"../best1.flac", "../best2.flac"} {
		got := frames(t, l.path(imported1(i+1)))
		assert.True(t, frames(t, l.path(best)) == got, "%d", i)
	}
	assert.True(t, len(frames(t, l.path(imported1(2)))) >
		len(frames(t, l.path("../rip/2.flac"))), "it is kept although larger")
	mp3 := l.read("../rip/3.mp3")
	assert.Contains(t, l.read("A/Album/03. T3.mp3"), mp3[len(mp3)-1128:len(mp3)-128])
	l.assertSettled()
}

// patch changes what a FLAC's header says.
func (l library) patch(path string, args ...string) {
	l.t.Helper()
	run(l.t, "metaflac", append(args, l.path(path))...)
}

const noMD5 = "--set-md5sum=00000000000000000000000000000000"

func TestFlacsThatSayLess(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{noMD5}, {"--set-total-samples=0"},
		{noMD5, "--set-total-samples=0"},
	} {
		l := newLibrary(t, music)
		l.audio("../rip/1.flac", cd, 1)
		l.setTags("../rip/1.flac", named(1))
		l.patch("../rip/1.flac", args...)
		before := l.input()
		out := l.jeeves(keepImport...)
		assert.Equal(t, 0, out.code, "%v: %s", args, out.stderr)
		l.assertHolds(imported1(1), cd, 1)
		assert.Contains(t, l.read("A/Album/.jeeves/lock.toml"), cd.md5(1))
		assert.Equal(t, before, l.input())
		l.assertSettled()
	}

	// Without an MD5, only counting shows that the header is wrong, and
	// encoding would cut what is past what it says.
	for samples, want := range map[string]string{
		"10000": "its header says that it has 10000 samples, but it has 22050",
		"30000": "smaller than the total number of samples",
	} {
		l := newLibrary(t, music)
		l.audio("../rip/1.flac", cd, 1)
		l.setTags("../rip/1.flac", named(1))
		l.patch("../rip/1.flac", noMD5, "--set-total-samples="+samples)
		refusedImport(t, l, want)
	}
}

// frameOffsets are where each frame of a FLAC starts.
func (l library) frameOffsets(path string) []int {
	l.t.Helper()
	var out []int
	analysis := run(l.t, "flac", "-a", "-c", "-s", l.path(path))
	for _, line := range strings.Split(analysis, "\n") {
		if _, offset, ok := strings.Cut(line, "\toffset="); ok {
			offset, _, _ = strings.Cut(offset, "\t")
			at, err := strconv.Atoi(offset)
			assert.NoError(l.t, err)
			out = append(out, at)
		}
	}
	return out
}

func TestFlacsWithFramesGone(t *testing.T) {
	t.Parallel()
	// A file without its length or MD5, with some frames.
	rip := func(change func(whole string, frames []int) string) library {
		l := newLibrary(t, music)
		l.audio("../rip/1.flac", cd, 1)
		l.setTags("../rip/1.flac", named(1))
		whole, frames := l.read("../rip/1.flac"),
			l.frameOffsets("../rip/1.flac")
		l.write("../rip/1.flac", change(whole, frames))
		l.patch("../rip/1.flac", noMD5, "--set-total-samples=0")
		return l
	}
	l := rip(func(whole string, frames []int) string {
		return whole[:frames[len(frames)-1]]
	})
	out := l.jeeves(keepImport...)
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Contains(t, out.stderr,
		"warning: can't tell whether 1.flac is complete\n")

	l = rip(func(whole string, frames []int) string {
		return whole[:frames[1]] + whole[frames[2]:]
	})
	refusedImport(t, l, "1.flac: the audio is damaged")
}

// refusedImport checks that an import fails, and changes nothing.
func refusedImport(t *testing.T, l library, problem string) output {
	t.Helper()
	before := snapshot(t, l.root)
	input := l.input()
	out := l.jeeves(keepImport...)
	assert.Equal(t, 1, out.code, "%s: %s", problem, out.stdout)
	assert.Contains(t, out.stderr, problem)
	assert.Equal(t, before, snapshot(t, l.root), "%s", problem)
	assert.Equal(t, input, l.input(), "%s", problem)
	assert.False(t, l.exists(".jeeves/import"), "%s", problem)
	assert.False(t, l.exists("A"), "%s", problem)
	return out
}

func TestOtherMetadataIsKept(t *testing.T) {
	t.Parallel()
	l := newLibrary(t, music)
	six := cd.with(func(s *sound) { s.channels, s.mask = 4, 0x107 })
	l.audio("../rip/1.wav", six, 1)
	l.setTags("../rip/1.wav", named(1))
	// A cue sheet, and application blocks that hold a chunk of a WAV.
	l.write("../a.wav", string(riff(chunk("JUNK", []byte("abcd")),
		chunk("fmt ", cd.format(1)), chunk("data", cd.samplesAsWAV(2)))))
	l.write("../a.cue",
		"FILE \"x\" WAVE\n  TRACK 01 AUDIO\n    INDEX 01 00:00:00\n")
	run(t, "flac", "--silent", "--keep-foreign-metadata",
		"--cuesheet="+l.path("../a.cue"), "-o", l.path("../rip/2.flac"),
		l.path("../a.wav"))
	l.setTags("../rip/2.flac", named(2))
	out := l.jeeves(keepImport...)
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	mask := "--show-tag=WAVEFORMATEXTENSIBLE_CHANNEL_MASK"
	assert.Equal(t, "WAVEFORMATEXTENSIBLE_CHANNEL_MASK=0x0107\n",
		run(t, "metaflac", mask, l.path(imported1(1))))
	blocks := run(t, "metaflac", "--list", l.path(imported1(1)))
	assert.NotContains(t, blocks, "APPLICATION")
	blocks = run(t, "metaflac", "--list", l.path(imported1(2)))
	assert.Contains(t, blocks, "(CUESHEET)")
	assert.Contains(t, blocks, "(APPLICATION)")
	l.assertSettled()
}

func TestAnID3TagInFrontOfAFlacIsRemoved(t *testing.T) {
	t.Parallel()
	l := newLibrary(t, music)
	l.audio("../rip/1.flac", cd, 1)
	l.setTags("../rip/1.flac", named(1))
	l.write("../rip/1.flac",
		id3Tag(4, [2]string{"TIT2", "\x03Lost"})+l.read("../rip/1.flac"))
	out := l.jeeves(keepImport...)
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Contains(t, out.stdout, "ID3v2 tag:\n    - (data)\n")
	assert.True(t, strings.HasPrefix(l.read(imported1(1)), "fLaC"))
	l.assertHolds(imported1(1), cd, 1)
}

// Chunks that flac doesn't know, and padding, aren't a reason to refuse.
func TestWavsWithUnusualChunks(t *testing.T) {
	t.Parallel()
	l := newLibrary(t, music)
	odd := sound{rate: 8001, bits: 8, channels: 1, seconds: 1, level: 0.5}
	info := chunk("LIST", append([]byte("INFO"), chunk("INAM", []byte("x\x00"))...))
	files := []struct {
		sound         sound
		before, after [][]byte
	}{
		{cd, [][]byte{chunk("JUNK", []byte("abc")), chunk("bext", make([]byte, 603))},
			[][]byte{chunk("cue ", make([]byte, 4)), info,
				chunk("smpl", make([]byte, 36)), chunk("iXML", []byte("<x/>x"))}},
		{odd, nil, nil},
		{odd, [][]byte{chunk("PEAK", make([]byte, 16))}, [][]byte{info}},
		{odd.with(func(s *sound) { s.bits = 24 }), nil, [][]byte{info}},
		// As libsndfile and Python write them, which flac warns about.
		{cd.with(func(s *sound) { s.bits, s.plain = 24, true }), nil, nil},
		{cd.with(func(s *sound) { s.bits, s.plain = 32, true }), nil, nil},
		// Fewer speakers than channels.
		{cd.with(func(s *sound) { s.channels, s.mask = 4, 0x3 }), nil, nil},
		// Chunks that are removed leave no room behind.
		{cd, [][]byte{chunk("JUNK", make([]byte, 200_000))}, nil},
	}
	for i, f := range files {
		parts := append([][]byte{}, f.before...)
		parts = append(parts, chunk("fmt ", f.sound.format(1)),
			chunk("data", f.sound.samplesAsWAV(i)))
		path := fmt.Sprintf("../rip/%d.wav", i+1)
		l.write(path, string(riff(append(parts, f.after...)...)))
		l.setTags(path, named(i+1))
	}
	out := l.jeeves(keepImport...)
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	for i, f := range files {
		l.assertHolds(imported1(i+1), f.sound, i)
		assert.True(t, len(l.read(imported1(i+1))) < 150_000, "%d", i)
	}
	l.assertSettled()
}

func TestFilesThatCannotBeConverted(t *testing.T) {
	t.Parallel()
	// Tagged first, and then cut or changed.
	tagged := func(ext string, change func([]byte) []byte) func(library) {
		return func(l library) {
			path := "../rip/1." + ext
			l.audio(path, cd, 1)
			l.setTags(path, named(1))
			l.write(path, string(change([]byte(l.read(path)))))
		}
	}
	// Written by hand, and then tagged.
	written := func(data []byte) func(library) {
		return func(l library) {
			l.write("../rip/1.wav", string(data))
			l.setTags("../rip/1.wav", named(1))
		}
	}
	// A plain WAV of this depth, cut or with a wrong data size.
	plain := func(bits int, change func([]byte) []byte) func(library) {
		s := cd.with(func(s *sound) { s.bits, s.plain = bits, true })
		return func(l library) {
			written(s.wav(1))(l)
			l.write("../rip/1.wav",
				string(change([]byte(l.read("../rip/1.wav")))))
		}
	}
	cut := func(d []byte) []byte { return d[:len(d)-3000] }
	dataSize := func(more int) func([]byte) []byte {
		return func(d []byte) []byte {
			at := strings.Index(string(d), "data") + 4
			size := int(binary.LittleEndian.Uint32(d[at:])) + more
			binary.LittleEndian.PutUint32(d[at:], uint32(size))
			return d
		}
	}
	thirtyTwo := cd.with(func(s *sound) { s.bits = 32 })
	silence := make([]byte, 40_000)
	// A square wave, half as loud as it can be.
	var floats []byte
	for i := range 2 * 22050 {
		value := float32(0.5)
		if i/100%2 == 1 {
			value = -0.5
		}
		floats = binary.LittleEndian.AppendUint32(floats,
			math.Float32bits(value))
	}
	for name, c := range map[string]struct {
		prepare func(library)
		problem string
	}{
		"surround AIFF": {func(l library) {
			l.audio("../rip/1.aiff",
				cd.with(func(s *sound) { s.channels = 6 }), 1)
			l.setTags("../rip/1.aiff", named(1))
		}, "1.aiff: flac "},
		"a cut WAV": {tagged("wav",
			func(d []byte) []byte { return d[:len(d)-3000] }), "1.wav: "},
		"a WAV cut inside a sample": {tagged("wav",
			func(d []byte) []byte { return d[:20_001] }), "1.wav: "},
		"a WAV cut to nothing": {tagged("wav",
			func(d []byte) []byte { return d[:30] }), "1.wav: "},
		"a cut AIFF": {tagged("aiff",
			func(d []byte) []byte { return d[:len(d)-3000] }), "1.aiff: "},
		// Sizes that agree with each other, but not with the description.
		"an AIFF with less audio than it says": {tagged("aiff", shortAIFF),
			"1.aiff: it has less audio than it says"},
		"floating point": {written(riff(chunk("fmt ", thirtyTwo.format(3)),
			chunk("data", floats))), "1.wav: flac "},
		"compressed": {written(riff(chunk("fmt ", cd.format(2)),
			chunk("data", silence))), "1.wav: "},
		"not a WAV": {func(l library) { l.write("../rip/1.wav", "RIFF") },
			"1.wav: "},
		"a size that was left out": {tagged("wav", func(d []byte) []byte {
			at := strings.Index(string(d), "data")
			copy(d[at+4:], "\xff\xff\xff\xff")
			return d
		}), "1.wav: "},
		"a cut 16-bit WAV":      {plain(16, cut), "1.wav: "},
		"a cut 24-bit WAV":      {plain(24, cut), "1.wav: "},
		"a cut 32-bit WAV":      {plain(32, cut), "1.wav: "},
		"16 bits, size too big": {plain(16, dataSize(64)), "1.wav: "},
		"24 bits, size too big": {plain(24, dataSize(66)), "1.wav: "},
		"32 bits, size too big": {plain(32, dataSize(64)), "1.wav: "},
		"16 bits, size short":   {plain(16, dataSize(-64)), "1.wav: "},
		"24 bits, size short":   {plain(24, dataSize(-66)), "1.wav: "},
		"32 bits, size short":   {plain(32, dataSize(-64)), "1.wav: "},
		"more speakers than channels": {written(cd.with(
			func(s *sound) { s.mask = 0x3f }).wav(1)), "1.wav: flac "},
		"a wrong RIFF size": {tagged("wav", func(d []byte) []byte {
			binary.LittleEndian.PutUint32(d[4:], uint32(len(d)))
			return d
		}), "1.wav: flac "},
		"an appended ID3v1 tag": {tagged("wav", func(d []byte) []byte {
			return append(d, append([]byte("TAG"), make([]byte, 125)...)...)
		}), "1.wav: flac "},
		"a big-endian AIFC": {func(l library) {
			l.audio("../rip/1.flac", cd, 1)
			run(t, "flac", "--silent", "-d", "--force-aiff-c-none-format",
				"-o", l.path("../rip/1.aifc"), l.path("../rip/1.flac"))
			assert.NoError(t, os.Remove(l.path("../rip/1.flac")))
			l.setTags("../rip/1.aifc", named(1))
			// The name of big-endian audio that macOS writes.
			l.write("../rip/1.aifc",
				strings.Replace(l.read("../rip/1.aifc"), "NONE", "twos", 1))
		}, "1.aifc: flac "},
		"RF64 by name": {func(l library) {
			l.audio("../rip/1.flac", cd, 1)
			l.setTags("../rip/1.flac", named(1))
			l.write("../rip/2.rf64", string(cd.wav(2)))
		}, "only FLAC, MP3, WAV, and AIFF can be imported: 2.rf64"},
		"a picture": {func(l library) {
			tagged("wav", func(d []byte) []byte { return d })(l)
			l.write("../cover", "\xff\xd8\xff\xe0 a picture")
			l.taglib("pictures", "../rip/1.wav",
				"Front Cover=x="+l.path("../cover"))
		}, "1.wav: it has a picture, which can't be kept yet"},
		"a picture in an AIFF": {func(l library) {
			tagged("aiff", func(d []byte) []byte { return d })(l)
			l.write("../cover", "\xff\xd8\xff\xe0 a picture")
			l.taglib("pictures", "../rip/1.aiff",
				"Back Cover=x="+l.path("../cover"))
		}, "1.aiff: it has a picture, which can't be kept yet"},
		"the same name twice": {func(l library) {
			for _, path := range []string{"../rip/1.wav", "../rip/x.flac"} {
				l.audio(path, cd, 1)
				l.setTags(path, named(1))
			}
		}, "another file is disc 1, track 1 too"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLibrary(t, music)
			c.prepare(l)
			out := refusedImport(t, l, c.problem)
			// Before the review, and about the input.
			assert.Equal(t, "", out.stdout)
			assert.NotContains(t, out.stderr, ".jeeves")
		})
	}
}

// shortAIFF removes audio from the end of an AIFF, and adjusts the sizes of
// the chunk that holds it and of the file, but not the number of samples.
func shortAIFF(d []byte) []byte {
	be := binary.BigEndian
	at := strings.Index(string(d), "SSND")
	size := int(be.Uint32(d[at+4:]))
	end := at + 8 + size
	out := append(append([]byte{}, d[:end-4000]...), d[end:]...)
	be.PutUint32(out[at+4:], uint32(size-4000))
	be.PutUint32(out[4:], uint32(len(out)-8))
	return out
}

// mixed3 is a rip with a FLAC, a WAV, and an MP3.
func mixed3(t *testing.T) library {
	t.Helper()
	l := newLibrary(t, music)
	for i, ext := range []string{"flac", "wav", "mp3"} {
		path := fmt.Sprintf("../rip/%d.%s", i+1, ext)
		l.audio(path, cd, i)
		l.setTags(path, named(i+1))
	}
	return l
}

func TestEncodersThatDoNotWork(t *testing.T) {
	t.Parallel()
	l := mixed3(t)
	real, err := exec.LookPath("flac")
	assert.NoError(t, err)
	l.audio("../other.flac", cd, 8)
	// The same samples, played faster.
	l.raw("../faster.flac", cd.data(0), 48_000)
	l.raw("../faster2.flac", cd.data(1), 48_000)
	// Only what encodes is replaced, with the output in $to.
	encoder := func(commands string) string {
		return script(t, `for a; do if [ "$p" = -o ]; then to=$a; fi; p=$a; done
case " $* " in *" -8 "*) ;; *) exec `+real+` "$@";; esac
whole() { `+real+` "$@" || exit 1; }
`+commands)
	}
	for name, c := range map[string]struct{ script, want string }{
		"failing": {`echo no space >&2; exit 1`, "flac failed"},
		"killed":  {`printf x > "$to"; kill -9 $$`, "flac was stopped"},
		"idle":    {`exit 0`, "1.flac: "},
		"empty":   {`: > "$to"`, "1.flac: "},
		"cut": {`whole "$@"; head -c 20000 "$to" > "$to.t"; mv "$to.t" "$to"`,
			"damaged"},
		"other audio": {`cp '` + l.path("../other.flac") + `' "$to"`,
			"flac changed the audio"},
		"another rate": {`case "$to" in *01.*) from='` +
			l.path("../faster.flac") + `';; *) from='` +
			l.path("../faster2.flac") + `';; esac; cp "$from" "$to"`,
			"flac changed"},
		"other tags": {`whole "$@"; metaflac --set-tag=MOOD=Sad "$to"`,
			"flac changed"},
	} {
		env := []string{
			"PATH=" + encoder(c.script) + ":" + os.Getenv("PATH"), ownCache(t),
		}
		before := snapshot(t, l.root)
		out, err := l.jeevesEnv(env, keepImport...)
		assert.Error(t, err, "%s: %s", name, out)
		assert.Contains(t, out, c.want, "%s", name)
		assert.Equal(t, before, snapshot(t, l.root), "%s", name)
		assert.False(t, l.exists(".jeeves/import"), "%s", name)
		assert.False(t, l.exists("A"), "%s", name)
	}
	// Missing altogether.
	folder := t.TempDir()
	link(t, folder, "rsgain")
	link(t, folder, "metaflac")
	out, err := l.jeevesEnv([]string{"PATH=" + folder}, keepImport...)
	assert.Error(t, err)
	assert.Contains(t, out, "can't run flac: ")
	assert.False(t, l.exists("A") || l.exists(".jeeves/import"))
}

func TestAKillWhileConverting(t *testing.T) {
	t.Parallel()
	l := mixed3(t)
	real, err := exec.LookPath("flac")
	assert.NoError(t, err)
	// Jeeves dies with a half-written result.
	path := script(t, `case " $* " in *" -8 "*) `+
		`for a; do if [ "$p" = -o ]; then echo half > "$a"; fi; p=$a; done; `+
		`kill -9 $PPID; exit 1;; esac; exec `+real+` "$@"`)
	_, err = l.jeevesEnv(
		[]string{"PATH=" + path + ":" + os.Getenv("PATH")}, keepImport...)
	assert.Error(t, err)
	assert.False(t, l.exists("A"))

	for at := 1; ; at++ {
		l := mixed3(t)
		input := l.input()
		cmd := l.env("JEEVES_CRASH_AT="+strconv.Itoa(at), keepImport...)
		out, err := cmd.CombinedOutput()
		if err == nil {
			assert.True(t, at > 10, "only %d crash points", at)
			break
		}
		status := cmd.ProcessState.Sys().(syscall.WaitStatus)
		assert.Equal(t, syscall.SIGKILL, status.Signal(), "%d: %s", at, out)
		assert.Equal(t, input, l.input(), "%d", at)
		if !l.exists("A") {
			assert.Equal(t, "0 items\n", l.jeeves("status").stdout, "%d", at)
			again := l.jeeves(keepImport...)
			assert.Equal(t, 0, again.code, "%d: %s", at, again.stderr)
			assert.False(t, l.exists(".jeeves/import"), "%d", at)
		}
		l.assertHolds(imported1(1), cd, 0)
		l.assertHolds(imported1(2), cd, 1)
		l.assertSettled()
	}
}

func TestProgressIsShownInATerminal(t *testing.T) {
	t.Parallel()
	l, s := mixed3(t), newServer(t)
	genre := uncomment("genre", `"Jazz"`)
	env, runs := counting(t, "rsgain")
	// Nothing can be cached here, so measuring again would show.
	l.write("../nocache", "")
	environment := []string{
		env, "XDG_CACHE_HOME=" + l.path("../nocache"),
		"VISUAL=" + l.editorScript(genre), "TMPDIR=" + l.temporary(),
	}
	out := s.typedEnv(l, environment, "e\ny\n", "import", "--keep-tags", "../rip")
	assert.Contains(t, out, "imported A/Album\n")
	assert.Equal(t, 1, strings.Count(out, "measuring A/Album"), "%q", out)
	for _, want := range []string{"1 of 2: ", "2 of 2: ", "converting A/Album",
		"compressing A/Album"} {
		assert.Contains(t, out, want)
	}
	assert.Equal(t, 1, len(runs()), "audio isn't measured again")

	// Not without a terminal.
	l = mixed3(t)
	got := l.jeeves(keepImport...)
	assert.Equal(t, "", got.stderr)
	assert.NotContains(t, got.stdout, "measuring")
}

// In the library, they are files that Jeeves doesn't manage.
func TestOnlyAnImportConverts(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.audio(album+"/03. Extra.wav", cd, 3)
	before := snapshot(t, l.root)
	out := l.jeeves("fix", "--yes")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Contains(t, out.stderr, "03. Extra.wav")
	assert.Equal(t, before, snapshot(t, l.root))
}
