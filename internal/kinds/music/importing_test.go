//go:build testhooks

package music_test

// Importing audio: that every sample arrives in a FLAC, and that nothing is
// left when it can't.

import (
	"encoding/binary"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
	"go.senan.xyz/taglib"

	"github.com/belak/jeeves/internal/audiotest"
)

// ripOf is a library beside a rip with this file, which has the tags of the
// first track.
func ripOf(t *testing.T, ext, content string, pictures ...pic) library {
	t.Helper()
	l := newLibrary(t)
	l.write("../rip/1."+ext, content)
	name(t, l.path("../rip/1."+ext), 1)
	l.embed("../rip/1."+ext, pictures...)
	return l
}

func imported(number int) string {
	return fmt.Sprintf("%s/%02d. T%d.flac", item, number, number)
}

// assertHolds checks that a FLAC holds exactly this audio.
func (l library) assertHolds(path string, s sound, seed int) {
	l.t.Helper()
	got := program(l.t, "metaflac", "--show-sample-rate", "--show-bps",
		"--show-channels", "--show-total-samples", "--show-md5sum",
		l.path(path))
	assert.Equal(l.t, fmt.Sprintf("%d\n%d\n%d\n%d\n%s\n", s.Rate, s.Bits,
		s.Channels, int(float64(s.Rate)*s.Seconds), s.MD5(seed)), got, "%s", path)
	program(l.t, "flac", "--test", "--silent", l.path(path))
}

// The conversion itself is tested with every depth and number of channels.
func TestEveryKindOfFileIsImported(t *testing.T) {
	if testing.Short() {
		t.Skip("the format matrix")
	}
	t.Parallel()
	deep := sound{Rate: 96_000, Bits: 24, Channels: 2, Seconds: 0.45, Level: 0.5}
	wide := sound{Rate: 96_000, Bits: 32, Channels: 6, Seconds: 0.45, Level: 0.5}
	odd := sound{Rate: 8001, Bits: 8, Channels: 1, Seconds: 1, Level: 0.5}
	chunk := audiotest.Chunk
	info := chunk("LIST",
		append([]byte("INFO"), chunk("INAM", []byte("x\x00"))...))
	// A WAV with these chunks around its audio.
	with := func(s sound, seed int, before, after []byte) string {
		return string(audiotest.RIFF(before, chunk("fmt ", s.Format(1)),
			chunk("data", s.WAVData(seed)), after))
	}
	junk := append(chunk("JUNK", []byte("abc")),
		chunk("bext", make([]byte, 603))...)
	behind := append(append(append(chunk("cue ", make([]byte, 4)), info...),
		chunk("smpl", make([]byte, 36))...), chunk("iXML", []byte("<x/>x"))...)
	changed := func(s sound, change func(*sound)) sound { return s.With(change) }
	plain := func(bits int) sound {
		return changed(cd, func(s *sound) { s.Bits, s.Plain = bits, true })
	}
	mapped := func(mask uint32) sound {
		return changed(cd, func(s *sound) { s.Channels, s.Mask = 4, mask })
	}

	l := newLibrary(t)
	files := []struct {
		ext     string
		sound   sound
		content string // or what the extension says
	}{
		{ext: "wav", sound: deep}, {ext: "aiff", sound: deep},
		{ext: "flac", sound: deep}, {ext: "flac", sound: wide},
		{ext: "wav", sound: cd}, {ext: "aifc", sound: cd},
		{"aif", cd, encoded(t, "aiff", cd, 6)},
		{"wave", cd, string(cd.WAV(7))}, {"BWF", cd, string(cd.WAV(8))},
		{"wav", cd, with(cd, 9, junk, behind)},
		{"wav", odd, with(odd, 10, chunk("PEAK", make([]byte, 16)), info)},
		// As libsndfile and Python write them, which flac warns about.
		{ext: "wav", sound: plain(24)}, {ext: "wav", sound: plain(32)},
		// Fewer speakers than channels, and unusual ones.
		{ext: "wav", sound: mapped(0x3)}, {ext: "wav", sound: mapped(0x107)},
		// Chunks that are removed leave no room behind.
		{"wav", cd, with(cd, 15, chunk("JUNK", make([]byte, 200_000)), nil)},
	}
	for i, f := range files {
		content := f.content
		if content == "" {
			content = encoded(t, f.ext, f.sound, i)
		}
		path := fmt.Sprintf("../rip/%02d.%s", i+1, f.ext)
		l.write(path, content)
		name(t, l.path(path), i+1)
	}
	got := l.imports(choice{})
	assert.Contains(t, got.review, "2 will be recompressed\n")
	assert.Contains(t, got.review, "14 will be converted to FLAC\n")
	for i, f := range files {
		l.assertHolds(imported(i+1), f.sound, i)
		if f.sound == cd {
			assert.True(t, len(l.read(imported(i+1))) < 150_000, "%d", i)
		}
	}
	assert.Equal(t, len(files)+2, len(l.files(item)), "with .jeeves")
	const mask = "WAVEFORMATEXTENSIBLE_CHANNEL_MASK"
	assert.Equal(t, mask+"=0x0107\n",
		program(t, "metaflac", "--show-tag="+mask, l.path(imported(15))))
	assert.NotContains(t,
		program(t, "metaflac", "--list", l.path(imported(10))), "APPLICATION")
	l.assertGains(true)
}

func TestFLACsAreEncodedAsFlacWouldAndKept(t *testing.T) {
	t.Parallel()
	l := newLibrary(t)
	encode := func(to string, seed int, args ...string) {
		t.Helper()
		l.write("x.wav", string(cd.WAV(seed)))
		l.write(to, "")
		program(t, "flac", append(args,
			"--silent", "--force", "-o", l.path(to), l.path("x.wav"))...)
		l.remove("x.wav")
	}
	encode("../rip/1.flac", 1, "-0")
	// Better than the best standard level.
	encode("../rip/2.flac", 2, "-8", "-e", "-p", "-l", "32", "--lax")
	encode("../best1", 1, "-8")
	encode("../best2", 2, "-8")
	l.write("../rip/3.mp3", mp3(t, 3))
	for i, file := range []string{"1.flac", "2.flac", "3.mp3"} {
		name(t, l.path("../rip/"+file), i+1)
	}
	got := l.imports(choice{})
	assert.Contains(t, got.review, "2 will be recompressed\n")
	assert.NotContains(t, got.review, "converted")
	audio := func(path string) string {
		_, audio := split(l.read(path))
		return audio
	}
	assert.True(t, audio(imported(1)) == audio("../best1"))
	assert.True(t, audio(imported(2)) == audio("../best2"),
		"it is kept although larger")
	assert.True(t, audio(item+"/03. T3.mp3") == mp3(t, 3))
}

const noMD5 = "--set-md5sum=00000000000000000000000000000000"

func TestFLACsWithoutAllThatTheirHeaderHas(t *testing.T) {
	t.Parallel()
	patched := func(args ...string) library {
		l := ripOf(t, "flac", encoded(t, "flac", cd, 1))
		program(t, "metaflac", append(args, l.path("../rip/1.flac"))...)
		return l
	}
	missing := [][]string{
		{noMD5, "--set-total-samples=0"}, {noMD5}, {"--set-total-samples=0"},
	}
	if testing.Short() {
		missing = missing[:1]
	}
	for _, args := range missing {
		l := patched(args...)
		l.imports(choice{})
		l.assertHolds(imported(1), cd, 1)
		assert.Contains(t, l.read(item+"/.jeeves/lock.toml"), cd.MD5(1))
	}
	// Without an MD5, only counting shows that the header is wrong, and
	// encoding would cut what is past what it says.
	patched(noMD5, "--set-total-samples=10000").refusesImport(choice{},
		"its header says that it has 10000 samples, but it has 22050")
	patched(noMD5, "--set-total-samples=30000").refusesImport(choice{},
		"smaller than the total number of samples")

	// Without its length either, a frame that is gone only shows if it isn't
	// the last.
	l := patched(noMD5, "--set-total-samples=0")
	whole := l.read("../rip/1.flac")
	var frames []int
	for line := range strings.Lines(
		program(t, "flac", "-a", "-c", "-s", l.path("../rip/1.flac"))) {
		if _, offset, ok := strings.Cut(line, "\toffset="); ok {
			offset, _, _ = strings.Cut(offset, "\t")
			at, err := strconv.Atoi(offset)
			assert.NoError(t, err)
			frames = append(frames, at)
		}
	}
	l.write("../rip/1.flac", whole[:frames[1]]+whole[frames[2]:])
	l.refusesImport(choice{}, "1.flac: the audio is damaged")
	l.write("../rip/1.flac", whole[:frames[len(frames)-1]])
	assert.Contains(t, l.imports(choice{}).warnings,
		"can't tell whether 1.flac is complete")
}

func TestOtherMetadataOfAFLACIsKept(t *testing.T) {
	t.Parallel()
	l := newLibrary(t)
	l.write("../a.wav", string(audiotest.RIFF(
		audiotest.Chunk("JUNK", []byte("abcd")),
		audiotest.Chunk("fmt ", cd.Format(1)),
		audiotest.Chunk("data", cd.WAVData(1)))))
	l.write("../a.cue",
		"FILE \"x\" WAVE\n  TRACK 01 AUDIO\n    INDEX 01 00:00:00\n")
	program(t, "flac", "--silent", "--keep-foreign-metadata",
		"--cuesheet="+l.path("../a.cue"), "-o", l.path("../a.flac"),
		l.path("../a.wav"))
	l = ripOf(t, "flac", l.read("../a.flac"))
	l.write("../rip/1.flac",
		audiotest.ID3(4, [2]string{"TIT2", "\x03Lost"})+l.read("../rip/1.flac"))
	assert.Contains(t, l.imports(choice{}).review,
		"ID3v2 tag:\n    - (data)\n")
	assert.HasPrefix(t, l.read(imported(1)), "fLaC")
	l.assertHolds(imported(1), cd, 1)
	blocks := program(t, "metaflac", "--list", l.path(imported(1)))
	assert.Contains(t, blocks, "(CUESHEET)")
	assert.Contains(t, blocks, "(APPLICATION)")
}

func TestFilesThatCannotBeConverted(t *testing.T) {
	t.Parallel()
	type change = func(string) string
	cutBy := func(n int) change {
		return func(d string) string { return d[:len(d)-n] }
	}
	cutTo := func(n int) change { return func(d string) string { return d[:n] } }
	number := func(d string, at int, n uint32) string {
		out := []byte(d)
		binary.LittleEndian.PutUint32(out[at:], n)
		return string(out)
	}
	dataSize := func(more int) change {
		return func(d string) string {
			at := strings.Index(d, "data") + 4
			size := binary.LittleEndian.Uint32([]byte(d[at:]))
			return number(d, at, uint32(int(size)+more))
		}
	}
	plain := func(bits int) string {
		return string(cd.With(func(s *sound) {
			s.Bits, s.Plain = bits, true
		}).WAV(1))
	}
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
	described := func(format, data []byte) string {
		return string(audiotest.RIFF(audiotest.Chunk("fmt ", format),
			audiotest.Chunk("data", data)))
	}
	whole := string(cd.WAV(1))
	for name, c := range map[string]struct {
		ext, content string
		change       change // once it is tagged
		problem      string
	}{
		"surround AIFF": {"aiff", encoded(t, "aiff",
			cd.With(func(s *sound) { s.Channels = 6 }), 1), nil, "1.aiff: flac "},
		"a cut WAV":                 {"wav", whole, cutBy(3000), "1.wav: "},
		"a WAV cut inside a sample": {"wav", whole, cutTo(20_001), "1.wav: "},
		"a WAV cut to nothing":      {"wav", whole, cutTo(30), "1.wav: "},
		"a cut AIFF": {"aiff", encoded(t, "aiff", cd, 1), cutBy(3000),
			"1.aiff: "},
		// Sizes that agree with each other, but not with the description.
		"an AIFF with less audio than it says": {"aiff",
			encoded(t, "aiff", cd, 1), shortAIFF,
			"1.aiff: it has less audio than it says"},
		"floating point": {"wav", described(cd.With(func(s *sound) {
			s.Bits = 32
		}).Format(3), floats), nil, "1.wav: flac "},
		"compressed": {"wav", described(cd.Format(2), make([]byte, 40_000)),
			nil, "1.wav: "},
		"a size that was left out": {"wav", whole, func(d string) string {
			return number(d, strings.Index(d, "data")+4, 0xffffffff)
		}, "1.wav: "},
		"a cut 16-bit WAV":      {"wav", plain(16), cutBy(3000), "1.wav: "},
		"a cut 24-bit WAV":      {"wav", plain(24), cutBy(3000), "1.wav: "},
		"a cut 32-bit WAV":      {"wav", plain(32), cutBy(3000), "1.wav: "},
		"16 bits, size too big": {"wav", plain(16), dataSize(64), "1.wav: "},
		"24 bits, size too big": {"wav", plain(24), dataSize(66), "1.wav: "},
		"32 bits, size too big": {"wav", plain(32), dataSize(64), "1.wav: "},
		"16 bits, size short":   {"wav", plain(16), dataSize(-64), "1.wav: "},
		"24 bits, size short":   {"wav", plain(24), dataSize(-66), "1.wav: "},
		"32 bits, size short":   {"wav", plain(32), dataSize(-64), "1.wav: "},
		"more speakers than channels": {"wav", string(cd.With(
			func(s *sound) { s.Mask = 0x3f }).WAV(1)), nil, "1.wav: flac "},
		"a wrong RIFF size": {"wav", whole, func(d string) string {
			return number(d, 4, uint32(len(d)))
		}, "1.wav: flac "},
		"an appended ID3v1 tag": {"wav", whole, func(d string) string {
			return d + audiotest.ID3v1("")
		}, "1.wav: flac "},
		// The name of big-endian audio that macOS writes.
		"a big-endian AIFC": {"aifc", encoded(t, "none.aifc", cd, 1),
			func(d string) string {
				return strings.Replace(d, "NONE", "twos", 1)
			}, "1.aifc: flac "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := ripOf(t, c.ext, c.content)
			if c.change != nil {
				l.write("../rip/1."+c.ext, c.change(l.read("../rip/1."+c.ext)))
			}
			l.refusesImport(choice{}, c.problem)
		})
	}

	l := newLibrary(t)
	l.write("../rip/1.wav", "RIFF")
	l.refusesImport(choice{}, "1.wav: ")
	l = ripOf(t, "flac", encoded(t, "flac", cd, 1))
	l.write("../rip/2.rf64", string(cd.WAV(2)))
	l.refusesImport(choice{},
		"only FLAC, MP3, WAV, and AIFF can be imported: 2.rf64")
	l.remove("../rip/2.rf64")
	l.write("../rip/x.wav", whole)
	taggedAs(t, l, "../rip/x.wav", 1)
	l.refusesImport(choice{}, "another file is disc 1, track 1 too")

	// In the library, they are files that Jeeves doesn't manage.
	l = duo(t)
	l.write(item+"/03. Extra.wav", whole)
	l.assertSettled()
}

func taggedAs(t *testing.T, l library, path string, number int) {
	t.Helper()
	name(t, l.path(path), number)
}

// shortAIFF removes audio from the end of an AIFF, and adjusts the sizes of
// the chunk that holds it and of the file, but not the number of samples.
func shortAIFF(d string) string {
	be := binary.BigEndian
	at := strings.Index(d, "SSND")
	size := int(be.Uint32([]byte(d[at+4:])))
	end := at + 8 + size
	out := []byte(d[:end-4000] + d[end:])
	be.PutUint32(out[at+4:], uint32(size-4000))
	be.PutUint32(out[4:], uint32(len(out)-8))
	return string(out)
}

func TestPicturesOfPCMAreCarriedOver(t *testing.T) {
	t.Parallel()
	cover, other := jpg(200, 200, 1), pngImage(100, 100, 2)
	for _, ext := range []string{"wav", "aiff"} {
		for name, c := range map[string]struct {
			art      string
			pictures []pic
			want     []string
			beside   files
		}{
			"album": {art: "album", pictures: []pic{front(cover), back(other)},
				want: only(cover), beside: files{"cover.jpg": cover}},
			"track": {art: "track", pictures: []pic{front(cover), back(other)},
				want: only(cover), beside: files{}},
			// Without a cover, the file keeps its pictures.
			"no cover": {art: "album", pictures: []pic{
				{"Back Cover", "a | b", other}, front("not an image")},
				want: []string{
					shown("Back Cover", "image/png", "a | b", other),
					shown("Front Cover", "image/jpeg", "", "not an image")},
				beside: files{}},
		} {
			t.Run(ext+" "+name, func(t *testing.T) {
				t.Parallel()
				l := ripOf(t, ext, encoded(t, ext, cd, 1), c.pictures...)
				l.settings("art = \"" + c.art + "\"")
				l.imports(choice{})
				assert.Equal(t, c.want, l.covers(imported(1)))
				assertSame(t, c.beside, l.images())
			})
		}
	}
}

func TestPicturesThatAFLACCannotHold(t *testing.T) {
	t.Parallel()
	large, fits := padded(most+1), padded(most)
	// Without the padding that TagLib adds, which would be too much for flac.
	rip := func(t *testing.T, art, kind, picture string) library {
		t.Helper()
		l := newLibrary(t)
		l.settings("art = \"" + art + "\"")
		l.write("../rip/1.wav", string(audiotest.RIFF(
			audiotest.Chunk("fmt ", cd.Format(1)),
			audiotest.Chunk("data", cd.WAVData(1)),
			audiotest.Chunk("id3 ", []byte(audiotest.ID3(4,
				[2]string{"TALB", "\x03Album"}, [2]string{"TPE2", "\x03A"},
				[2]string{"TIT2", "\x03T1"}, [2]string{"TRCK", "\x031"},
				[2]string{"APIC", "\x00image/jpeg\x00" + kind + "\x00" +
					picture}))))))
		return l
	}
	const frontCover, backCover = "\x03", "\x04"
	t.Run("a cover", func(t *testing.T) {
		t.Parallel()
		// The original becomes the cover file, and the copy is smaller.
		l := rip(t, "album", frontCover, large)
		l.imports(choice{})
		assertSame(t, files{"cover.jpg": large}, l.images())
		assert.Equal(t, 1, len(l.covers(imported(1))))
		assert.NotEqual(t, only(large), l.covers(imported(1)))
	})
	t.Run("the largest of a track", func(t *testing.T) {
		t.Parallel()
		l := rip(t, "track", frontCover, fits)
		l.imports(choice{})
		assert.Equal(t, only(fits), l.covers(imported(1)))
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		rip(t, "track", frontCover, large).refusesImport(choice{}, fmt.Sprintf(
			"1.wav: its front cover takes %d bytes, but a FLAC can only hold %d",
			most+1, most))
		// Without a cover, the file keeps its pictures.
		rip(t, "album", backCover, large).refusesImport(choice{},
			"1.wav: its back cover takes")
	})
}

// Singles that aren't on any album have no numbers.
func TestTracksWithoutANumber(t *testing.T) {
	t.Parallel()
	l := newLibrary(t)
	untitled := map[string][]string{"ALBUM": {"Album"}, "ALBUMARTIST": {"A"}}
	for name, content := range map[string]string{
		"Stars.flac": flac(t, 1), "Matter.flac": flac(t, 2), "Mix.mp3": mp3(t, 3),
	} {
		l.write("../rip/"+name, content)
		tags := maps.Clone(untitled)
		tags["TITLE"] = []string{strings.TrimSuffix(name, filepath.Ext(name))}
		assert.NoError(t, taglib.WriteTags(
			l.path("../rip/"+name), tags, taglib.Clear))
	}
	// One that has a number keeps it.
	l.write("../rip/one.flac", tagged(t, 1))
	l.imports(choice{})
	for _, name := range []string{"Stars.flac", "Matter.flac", "Mix.mp3"} {
		tags := l.tags(item + "/" + name)
		for _, tag := range []string{"TRACKNUMBER", "TRACKTOTAL", "DISCNUMBER"} {
			assert.Zero(t, tags[tag], "%s: %s", name, tag)
		}
	}
	assert.Equal(t, []string{"1"}, l.tags(oneFLAC)["DISCNUMBER"])
	lock := l.read(item + "/.jeeves/lock.toml")
	for _, key := range []string{"1-01", "x-01", "x-02", "x-03"} {
		assert.Contains(t, lock, "[file.'"+key+"']")
	}

	dst := l.converting("")
	_, err := dst.sync(l)
	assert.NoError(t, err)
	dst.read(item + "/Stars.mp3")
	review, err := dst.sync(l)
	assert.NoError(t, err)
	assert.Equal(t, "", review)
}

// An MP3 can be cut without any sign but its Info header.
func TestACutMP3IsWarnedAbout(t *testing.T) {
	t.Parallel()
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
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLibrary(t)
			s := cd.With(func(s *sound) {
				s.Channels, s.Seconds = c.channels, 10
			})
			l.write("../x.wav", string(s.WAV(1)))
			assert.NoError(t, os.Mkdir(l.path("../rip"), 0o755))
			program(t, "lame", append(c.args, "--silent",
				l.path("../x.wav"), l.path("../rip/1.mp3"))...)
			taggedAs(t, l, "../rip/1.mp3", 1)
			content := l.read("../rip/1.mp3")
			if c.cut {
				content = content[:len(content)/2]
			}
			l.write("../rip/1.mp3", content)
			got := l.imports(choice{})
			if c.cut {
				assert.Contains(t, got.warnings, "1.mp3 may be cut off: it says "+
					"it is 0:10 long, but only 0:05 can be decoded")
			} else {
				assert.NotContains(t, got.warnings, "cut off")
			}
		})
	}
}
