package e2e

import (
	"crypto/md5"
	"encoding/binary"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
)

// unsynchronize puts a 0 after each 0xff that could look like audio or like
// this.
func unsynchronize(s string) string {
	var out []byte
	for i := range len(s) {
		out = append(out, s[i])
		if s[i] == 0xff && (i+1 == len(s) || s[i+1] == 0 || s[i+1] >= 0xe0) {
			out = append(out, 0)
		}
	}
	return string(out)
}

// rawTag is an ID3v2 tag with these flags and content.
func rawTag(version, flags int, content string) string {
	return "ID3" + string([]byte{byte(version), 0, byte(flags)}) +
		syncsafe(len(content)) + content
}

// frame is an ID3v2.3 or 2.4 frame with a stated size and these flags.
func frame(id string, version, size int, flags, body string) string {
	encoded := syncsafe(size)
	if version == 3 {
		encoded = string(binary.BigEndian.AppendUint32(nil, uint32(size)))
	}
	return id + encoded + flags + body
}

// Unsynchronization is undone only where the bytes can have had it done.
func TestUnsynchronizedPictures(t *testing.T) {
	t.Parallel()
	// As a JPEG, with the stuffing and markers that look like it was done.
	jpeg := "\xff\xd8\xff\xe0 a\xff\x00b\xff\x00\x00c\xff\xd9"
	apic := "\x00image/jpeg\x00\x04back\x00" + jpeg
	pic := "\x00JPG\x04back\x00" + jpeg
	title := "\x00Old"
	real23 := frame("APIC", 3, len(apic), "\x00\x00", apic) +
		frame("TIT2", 3, len(title), "\x00\x00", title)
	old := "PIC" + string([]byte{0, 0, byte(len(pic))}) + pic
	stored := unsynchronize(apic)
	length := syncsafe(len(apic))

	for name, tag := range map[string]string{
		"2.2":            rawTag(2, 0x80, unsynchronize(old)),
		"2.3":            rawTag(3, 0x80, unsynchronize(real23)),
		"2.4 by frame":   rawTag(4, 0, frame("APIC", 4, len(stored), "\x00\x02", stored)),
		"2.4 by tag":     rawTag(4, 0x80, frame("APIC", 4, len(stored), "\x00\x00", stored)),
		"2.4 and length": rawTag(4, 0, frame("APIC", 4, len(stored)+4, "\x00\x03", length+stored)),
		"2.2 falsely":    rawTag(2, 0x80, old),
		"2.3 falsely":    rawTag(3, 0x80, real23+strings.Repeat("\x00", 20)),
		"a frame falsely": rawTag(4, 0,
			frame("APIC", 4, len(apic), "\x00\x02", apic)),
		"a tag falsely": rawTag(4, 0x80,
			frame("APIC", 4, len(apic), "\x00\x00", apic)),
		"falsely with length": rawTag(4, 0,
			frame("APIC", 4, len(apic)+4, "\x00\x03", length+apic)),
	} {
		l := bonus(t)
		l.write(bonusPath, tag+l.read(bonusPath))
		l.fix(".")
		assert.Equal(t, []string{fmt.Sprintf(
			"Back Cover, image/jpeg, back, %x", md5.Sum([]byte(jpeg))),
		}, l.taglib("covers", fixedBonus), "%s", name)
	}

	// The length says it was done, and the bytes that it wasn't.
	l := bonus(t)
	odd := "\xff\xe0\xff\x00x"
	l.write(bonusPath, rawTag(4, 0, frame("PRIV", 4, len(odd)+4, "\x00\x03",
		syncsafe(len(odd)-1)+odd))+l.read(bonusPath))
	assert.Contains(t, l.fails("in"), "unsynchroni")
}

// A frame that isn't as it should be still has what it holds listed.
func TestCommentsWithoutTextAreListed(t *testing.T) {
	t.Parallel()
	for version, ids := range map[int][2]string{
		2: {"COM", "ULT"}, 3: {"COMM", "USLT"}, 4: {"COMM", "USLT"},
	} {
		tag := id3Tag(version,
			[2]string{ids[0], "\x00engunended"},
			[2]string{ids[1], "\x00engdescribed\x00"},
		)
		want := []string{
			"COMM:\n    - unended\n", "USLT:\n    - described\n",
		}
		l := bonus(t)
		l.write(bonusPath, tag+l.read(bonusPath))
		screen := l.ok("in")
		for _, line := range want {
			assert.Contains(t, screen, line, "2.%d", version)
		}
		l.fix(".")

		flac := settled(t)
		flac.write(first, tag+flac.read(first))
		screen = flac.ok(album)
		for _, line := range want {
			assert.Contains(t, screen, "ID3v2 "+line, "2.%d", version)
		}
	}
}

func TestAnAPETagWithoutTheHeaderItAnnounces(t *testing.T) {
	t.Parallel()
	l := bonus(t)
	ape := []byte(apeTag("MOOD", "calm"))
	ape[len(ape)-32+23] = 0x80 // the flag for a header
	l.write(bonusPath, l.read(bonusPath)+string(ape))
	assert.Contains(t, l.fails("in"), "its APE tag is damaged")
}

// A total in the number's tag is never lost unseen.
func TestFoldedTotals(t *testing.T) {
	t.Parallel()
	const one = album + "/01. So What.flac"
	set := func(l library, path, name, value string) {
		run(t, "metaflac", "--remove-tag="+name,
			"--set-tag="+name+"="+value, l.path(path))
	}
	remove := func(l library, path, name string) {
		run(t, "metaflac", "--remove-tag="+name, l.path(path))
	}

	// The right total settles, with or without a tag of its own.
	l := settled(t)
	set(l, one, "TRACKNUMBER", "1/2")
	set(l, one, "DISCNUMBER", "1/1")
	assert.Equal(t, "no changes\n", l.ok(album))
	remove(l, one, "TRACKTOTAL")
	remove(l, one, "DISCTOTAL")
	assert.Equal(t, "no changes\n", l.ok(album))

	// Without one, it is the total.
	set(l, one, "TRACKNUMBER", "1/12")
	assert.Contains(t, l.dryRunAll(album), "disc_tracks:\n    - 12\n    + 2\n")

	// Beside one that differs, it is shown as it is.
	set(l, one, "TRACKTOTAL", "2")
	set(l, one, "DISCNUMBER", "1/3")
	set(l, one, "DISCTOTAL", "1")
	screen := l.ok(album)
	assert.Contains(t, screen, "1-01 TRACKNUMBER:\n    - 1/12\n")
	assert.Contains(t, screen, "1-01 DISCNUMBER:\n    - 1/3\n")
	l.fix(".")
	assert.SliceContains(t, l.tags(one), "TRACKNUMBER=1")

	set(l, one, "TRACKNUMBER", "1/x")
	assert.Contains(t, l.ok(album), "number:\n    - 1/x\n    + 1\n")

	mp3 := bonus(t)
	mp3.setTags(bonusPath, []tag{{"TRACKNUMBER", "1/12"}})
	assert.Contains(t, mp3.dryRunAll("in"), "disc_tracks:\n    - 12\n    + 1\n")
}

func (l library) dryRunAll(item string) string {
	l.t.Helper()
	out := l.jeeves("fix", "--dry-run", "--all", item)
	assert.Equal(l.t, 0, out.code, "%s", out.stderr)
	return out.stdout
}

// What lies between the tags and the audio is named.
func TestWhatIsWrongWithAnMP3IsSaid(t *testing.T) {
	t.Parallel()
	for want, content := range map[string]func(string) string{
		"100 bytes between its tags and the first MPEG frame": func(a string) string {
			return id3Tag(4) + strings.Repeat("\x00", 100) + a
		},
		"frame TIT2: its size is 127, but only 1 bytes are left": func(a string) string {
			return rawTag(4, 0, "TIT2\x00\x00\x00\x7f\x00\x00x") + a
		},
	} {
		l := bonus(t)
		l.write(bonusPath, content(l.read(bonusPath)))
		assert.Contains(t, l.fails("in"), want)
	}
}

// keepingTimes changes the last byte of a file, and keeps its size and time.
func (l library) keepingTimes(path string) {
	l.t.Helper()
	info, err := os.Stat(l.path(path))
	assert.NoError(l.t, err)
	content := []byte(l.read(path))
	content[len(content)-1] ^= 1
	l.write(path, string(content))
	assert.NoError(l.t,
		os.Chtimes(l.path(path), time.Time{}, info.ModTime()))
}

// On FAT, a file that changed can look as it did.
func TestAStaleCacheDoesNotHideOtherAudio(t *testing.T) {
	t.Parallel()
	l := bonus(t)
	folder := t.TempDir()
	env := []string{"JEEVES_FAT=" + l.root, "XDG_CACHE_HOME=" + folder}
	out, err := l.jeevesEnv(env, "status")
	assert.NoError(t, err, "%s", out)
	l.keepingTimes(bonusPath)
	out, err = l.jeevesEnv(env, "status")
	assert.NoError(t, err, "the cache wasn't used: %s", out)

	out, err = l.jeevesEnv(env, "fix", "--yes")
	assert.Error(t, err)
	assert.Contains(t, out, "content doesn't match the lockfile")
	assert.NotContains(t, out, "read back")
	assert.Equal(t, 0, len(snapshot(t, folder)), "the entry is dropped")
}

// Hashes that were calculated are kept, even if another file is wrong.
func TestHashesAreKeptWhenAFileFails(t *testing.T) {
	t.Parallel()
	l := mixed(t)
	folder := t.TempDir()
	// The MP3 comes second, and is fine.
	l.edit(kob+"/.jeeves/lock.toml", "flac-md5:", "flac-md5:00", 1)
	l.withoutMD5(kob + "/a.flac")
	out, err := l.jeevesEnv([]string{"XDG_CACHE_HOME=" + folder}, "status")
	assert.Error(t, err, "%s", out)
	content, err := os.ReadFile(cacheFile(t, folder))
	assert.NoError(t, err)
	assert.Contains(t, string(content), "a.flac")
}

func TestPicturesThatCannotBeKeptAreSaidAtOnce(t *testing.T) {
	t.Parallel()
	for name, tag := range map[string]string{
		"compressed": rawTag(4, 0, frame("APIC", 4, 8, "\x00\x08", "zzzzzzzz")),
		"GIF":        id3Tag(2, [2]string{"PIC", "\x00GIF\x03\x00gif"}),
	} {
		l := bonus(t)
		l.write(bonusPath, tag+l.read(bonusPath))
		assert.Contains(t, l.fails("in"), "a picture that can't be kept", "%s", name)
	}
	l := settled(t)
	content := l.read(first)
	l.write(first, content[:42]+"\x06\x00\x00\x02no"+content[42:])
	assert.Contains(t, l.fails(album), "a picture that can't be kept")
}

func TestTwoTagsOfAKind(t *testing.T) {
	t.Parallel()
	id3v1 := func(title string) string {
		return "TAG" + title + strings.Repeat("\x00", 124-len(title)) + "\xff"
	}
	l := bonus(t)
	audio := l.read(bonusPath)
	l.write(bonusPath, audio+id3v1("one")+id3v1("two"))
	assert.Contains(t, l.ok("in"), "ID3v1 title:\n    - two\n    - one\n")
	l.fix(".")

	flac := settled(t)
	original := flac.read(first)
	flac.write(first, id3Tag(4, [2]string{"TIT2", "\x03one"})+
		id3Tag(3, [2]string{"TIT2", "\x00two"})+original+
		id3v1("three")+id3v1("four"))
	screen := flac.ok(album)
	for _, want := range []string{
		"ID3v2 TITLE:\n    - one\n    - two\n",
		"ID3v1 title:\n    - four\n    - three\n",
	} {
		assert.Contains(t, screen, want)
	}
	flac.fix(".")
	assert.True(t, strings.HasPrefix(flac.read(first), "fLaC"))
}

func lyrics3(fields string) string {
	begin := "LYRICSBEGIN" + fields
	return begin + fmt.Sprintf("%06d", len(begin)) + "LYRICS200"
}

func TestLyrics3AndEnhancedTagsAreRemoved(t *testing.T) {
	t.Parallel()
	l := bonus(t)
	audio := l.read(bonusPath)
	id3v1 := "TAG" + strings.Repeat("\x00", 124) + "\xff"
	plus := "TAG+" + strings.Repeat("\x00", 223)
	l.write(bonusPath, audio+apeTag("MOOD", "calm")+
		lyrics3("LYR00002la")+plus+id3v1)
	screen := l.ok("in")
	for _, want := range []string{
		"APE MOOD:\n    - calm\n", "Lyrics3:\n    - (data)\n",
		"TAG+:\n    - (data)\n",
	} {
		assert.Contains(t, screen, want)
	}
	// The hash is that of the audio alone.
	l.fix(".")
	assertBare(t, l, fixedBonus, fmt.Sprintf("mpeg-md5:%x", md5.Sum([]byte(audio))))

	other := bonus(t)
	other.write(bonusPath, other.read(bonusPath)+"000099LYRICS200")
	assert.Contains(t, other.fails("in"), "its Lyrics3 tag is damaged")
}

func TestLanguagesOfSeveralCommentsAreShown(t *testing.T) {
	t.Parallel()
	tag := id3Tag(4,
		[2]string{"COMM", "\x03eng\x00hello"},
		[2]string{"COMM", "\x03deu\x00hallo"},
		[2]string{"COMM", "\x03franame\x00salut"},
		[2]string{"USLT", "\x03eng\x00la"},
	)
	l := bonus(t)
	l.write(bonusPath, tag+l.read(bonusPath))
	screen := l.ok("in")
	for _, want := range []string{
		"COMM (deu):\n    - hallo\n", "COMM (eng):\n    - hello\n",
		"COMM name (fra):\n    - salut\n",
	} {
		assert.Contains(t, screen, want)
	}
	// One that is the only one needs no language.
	assert.NotContains(t, screen, "USLT")
	assert.NotContains(t, screen, "COMMENT:NAME")
	l.fix(".")

	flac := settled(t)
	flac.write(first, tag+flac.read(first))
	assert.Contains(t, flac.ok(album), "ID3v2 COMMENT (deu):\n    - hallo\n")
}

func TestADamagedFlacWithoutAnMD5(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.withoutMD5(first)
	content := []byte(l.read(first))
	at := len(content) / 2
	for i := range 64 {
		content[at+i] ^= 0x55
	}
	l.write(first, string(content))
	assert.Contains(t, l.fails(album), "flac failed")
}

func TestAnID3v23ExtendedHeader(t *testing.T) {
	t.Parallel()
	l := bonus(t)
	title := "\x00Old"
	// Its size, which leaves itself out, flags, and the size of the padding.
	extended := "\x00\x00\x00\x06\x00\x00\x00\x00\x00\x00"
	l.write(bonusPath, rawTag(3, 0x40, extended+
		frame("TIT2", 3, len(title), "\x00\x00", title))+l.read(bonusPath))
	// TagLib can't read past one, so the value is listed by its frame.
	assert.Contains(t, l.ok("in"), "TIT2:\n    - Old\n")
	l.fix(".")
	assert.Equal(t, bonusTags(), l.taglib("get", fixedBonus))
}
