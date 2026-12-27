//go:build testhooks

package e2e

// Choosing covers and embedding them in the files of a library.

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"
	"golang.org/x/sys/unix"
)

const (
	coverFLAC = album + "/01. So What.flac"
	coverMP3  = album + "/02. Blue in Green.mp3"
	coverOver = album + "/.jeeves/overrides.toml"
)

func picture(width, height, seed int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.SetRGBA(x, y, color.RGBA{uint8(x + seed*40),
				uint8(y + seed*90), uint8(x + y), 255})
		}
	}
	return img
}

func jpg(t *testing.T, width, height, seed int) string {
	t.Helper()
	var out bytes.Buffer
	assert.NoError(t, jpeg.Encode(&out, picture(width, height, seed), nil))
	return out.String()
}

func pngImage(t *testing.T, width, height, seed int) string {
	t.Helper()
	var out bytes.Buffer
	assert.NoError(t, png.Encode(&out, picture(width, height, seed)))
	return out.String()
}

// cutImage has a readable header, but not all of its content.
func cutImage(image string) string { return image[:len(image)/2] }

type pic struct{ kind, desc, data string }

func front(data string) pic { return pic{"Front Cover", "", data} }

// embed replaces a file's pictures.
func (l library) embed(path string, pictures ...pic) {
	l.t.Helper()
	var args []string
	for i, p := range pictures {
		name := fmt.Sprintf("../embed-%d", i)
		l.write(name, p.data)
		args = append(args, p.kind+"="+p.desc+"="+l.path(name))
	}
	l.taglib("pictures", path, args...)
}

// covers lists a file's pictures as TagLib sees them.
func (l library) covers(path string) []string {
	l.t.Helper()
	return l.taglib("covers", path)
}

func shown(kind, mime, desc, data string) string {
	return fmt.Sprintf("%s, %s, %s, %x", kind, mime, desc, md5.Sum([]byte(data)))
}

// only is how covers shows a file whose only picture is this cover.
func only(data string) []string {
	return []string{shown("Front Cover", "image/jpeg", "", data)}
}

// image is what a FLAC embeds as its first picture.
func (l library) image(path string) (string, image.Config) {
	l.t.Helper()
	out, err := exec.Command(
		"metaflac", "--export-picture-to=-", l.path(path)).Output()
	assert.NoError(l.t, err)
	config, _, err := image.DecodeConfig(bytes.NewReader(out))
	assert.NoError(l.t, err)
	return string(out), config
}

// duo is an album of a FLAC and an MP3 with nothing left to change.
func duo(t *testing.T) library {
	t.Helper()
	l := newLibrary(t, music)
	flac := l.flac(coverFLAC, 1, nil)
	mp3 := l.mp3(coverMP3, 2)
	lock := `
version = 1
metadata = "musicbrainz:7e2d1c3a"

[item]
album = "Kind of Blue"
albumartist = "Miles Davis"
date = "1959-08-17"
`
	for i, file := range [][3]string{
		{"So What", "01. So What.flac", "flac-md5:" + flac},
		{"Blue in Green", "02. Blue in Green.mp3", mp3},
	} {
		lock += fmt.Sprintf("\n[file.\"1-0%d\"]\nname = %q\nhash = %q\n"+
			"title = %q\ndisc = 1\nnumber = %d\n",
			i+1, file[1], file[2], file[0], i+1)
	}
	l.write(album+"/.jeeves/lock.toml", lock)
	l.fix(".")
	return l
}

// broken checks that an item can't be fixed, and that trying changes
// nothing.
func (l library) broken(problem string) {
	l.t.Helper()
	before := snapshot(l.t, l.root)
	for _, args := range [][]string{{"fix", "--yes"}, {"status"}} {
		out := l.jeeves(args...)
		assert.Equal(l.t, 1, out.code, "%s: %s", problem, out.stdout)
		assert.Contains(l.t, out.stderr, problem)
		assert.Contains(l.t, out.stderr, album)
	}
	assert.Equal(l.t, before, snapshot(l.t, l.root))
}

// warnings is what status warns about.
func (l library) warnings() string {
	l.t.Helper()
	out := l.jeeves("status")
	assert.Equal(l.t, 0, out.code, "%s", out.stderr)
	return out.stderr
}

func TestTheCoverFileIsEmbedded(t *testing.T) {
	t.Parallel()
	l := duo(t)
	// The larger one in a file doesn't matter.
	old := jpg(t, 800, 800, 1)
	l.embed(coverFLAC, front(old))
	original := jpg(t, 600, 500, 2)
	l.write(album+"/Cover.JPG", original)

	screen := l.ok(".")
	change := func(old string) string {
		return fmt.Sprintf("cover:\n%s    + 600x500 JPEG, %d bytes\n",
			old, len(original))
	}
	before := fmt.Sprintf("    - 800x800 JPEG, %d bytes\n", len(old))
	assert.Contains(t, screen, "  1-01 "+change(before))
	assert.Contains(t, screen, "  1-02 "+change(""))
	assert.Contains(t, screen, "\n2 changes\n")
	assert.Contains(t, l.jeeves("status").stdout, ": 2 changes\n")

	l.fix(".")
	for _, path := range []string{coverFLAC, coverMP3} {
		assert.Equal(t, only(original), l.covers(path))
	}
	assert.Equal(t, original, l.read(album+"/Cover.JPG"))

	// Another image of the same size is another cover.
	other := jpg(t, 600, 500, 3)
	l.write(album+"/Cover.JPG", other)
	l.fix(".")
	for _, path := range []string{coverFLAC, coverMP3} {
		assert.Equal(t, only(other), l.covers(path))
	}
}

func TestLargeCoversAreScaledAndPNGsConverted(t *testing.T) {
	t.Parallel()
	l := duo(t)
	for _, c := range []struct {
		name, original string
		width, height  int
	}{
		{"cover.jpg", jpg(t, 1500, 1200, 1), 1024, 819},
		{"cover.png", pngImage(t, 700, 1400, 2), 512, 1024},
		{"cover.png", pngImage(t, 200, 100, 3), 200, 100},
	} {
		l.write(album+"/"+c.name, c.original)
		l.fix(".")
		flac := l.covers(coverFLAC)
		assert.Equal(t, 1, len(flac))
		assert.HasPrefix(t, flac[0], "Front Cover, image/jpeg, ")
		assert.NotEqual(t, only(c.original), flac)
		assert.Equal(t, flac, l.covers(coverMP3))
		_, config := l.image(coverFLAC)
		assert.Equal(t, [2]int{c.width, c.height},
			[2]int{config.Width, config.Height})
		assert.Equal(t, c.original, l.read(album+"/"+c.name))

		// Nothing depends on the cache.
		before := snapshot(t, l.root)
		out, err := l.env(ownCache(t), "fix", "--yes").CombinedOutput()
		assert.NoError(t, err, "%s", out)
		assert.Equal(t, "no changes\n", string(out))
		assert.Equal(t, before, snapshot(t, l.root))
		assert.NoError(t, os.Remove(l.path(album+"/"+c.name)))
		l.fix(".")
		for _, made := range []string{"cover.jpg", "cover.png"} {
			_ = os.Remove(l.path(album + "/" + made))
		}
	}
}

// A FLAC can't hold it, and MP3s get the same bytes.
func TestACoverFileOfTooManyBytesIsEncodedAgain(t *testing.T) {
	t.Parallel()
	l := duo(t)
	large := jpg(t, 300, 300, 1)
	large += strings.Repeat("\x00", 17<<20-len(large))
	l.write(album+"/cover.jpg", large)
	l.fix(".")
	_, config := l.image(coverFLAC)
	assert.Equal(t, 300, config.Width)
	assert.Equal(t, l.covers(coverFLAC), l.covers(coverMP3))
	assert.True(t, l.read(album+"/cover.jpg") == large)

	// The largest that both can hold.
	large = large[:1<<24-1024]
	l.write(album+"/cover.jpg", large)
	l.fix(".")
	for _, path := range []string{coverFLAC, coverMP3} {
		assert.Equal(t, only(large), l.covers(path))
	}
}

func TestAWrongCacheEmbedsNothingWrong(t *testing.T) {
	t.Parallel()
	l := duo(t)
	cache := t.TempDir()
	run := func(args ...string) string {
		out, err := l.env("XDG_CACHE_HOME="+cache, args...).Output()
		assert.NoError(t, err, "%s", out)
		return string(out)
	}
	l.write(album+"/cover.png", pngImage(t, 300, 300, 1))
	run("fix", "--yes")
	right := l.covers(coverFLAC)
	notes := snapshot(t, cache+"/jeeves/notes")
	assert.True(t, len(notes) > 0)
	for path := range notes {
		assert.NoError(t, os.WriteFile(
			path, []byte(`"sha256:00 1x1 JPEG, 1 bytes"`), 0o644))
	}
	assert.Equal(t, "no changes\n", run("fix", "--yes"))
	assert.Equal(t, right, l.covers(coverFLAC))
}

func TestTheLargestEmbeddedCoverBecomesTheCoverFile(t *testing.T) {
	t.Parallel()
	l := duo(t)
	// The wide one has more pixels, but its shorter side is shorter.
	wide := jpg(t, 1600, 700, 1)
	square := pngImage(t, 800, 800, 2)
	l.embed(coverFLAC, front(wide))
	l.embed(coverMP3, front(square))

	screen := l.ok(".")
	assert.Contains(t, screen, fmt.Sprintf("  cover.png:\n    + 800x800 PNG, "+
		"%d bytes, from the cover in 02. Blue in Green.mp3\n", len(square)))
	assert.False(t, l.exists(album+"/cover.png"))

	l.fix(".")
	assert.Equal(t, square, l.read(album+"/cover.png"))
	assert.Equal(t, l.covers(coverFLAC), l.covers(coverMP3))
	_, config := l.image(coverFLAC)
	assert.Equal(t, 800, config.Width)

	// An equal one doesn't win over the first.
	l = duo(t)
	first := jpg(t, 500, 500, 1)
	l.embed(coverFLAC, front(first))
	l.embed(coverMP3, front(jpg(t, 900, 500, 2)))
	l.fix(".")
	assert.Equal(t, first, l.read(album+"/cover.jpg"))
	assert.Equal(t, only(first), l.covers(coverMP3))
}

func TestAKillNeverLosesTheOnlyCover(t *testing.T) {
	t.Parallel()
	original := pngImage(t, 400, 400, 1)
	pristine := duo(t)
	pristine.embed(coverFLAC, front(original))
	for at := 1; ; at += stride(1) {
		l := pristine.copy(t)
		cmd := l.env("JEEVES_CRASH_AT="+strconv.Itoa(at), "fix", "--yes")
		out, err := cmd.CombinedOutput()
		if err != nil {
			status := cmd.ProcessState.Sys().(syscall.WaitStatus)
			assert.Equal(t, syscall.SIGKILL, status.Signal(), "%d: %s", at, out)
			l.yes()
		}
		l.assertSettled()
		assert.Equal(t, original, l.read(album+"/cover.png"), "%d", at)
		assert.Equal(t, l.covers(coverFLAC), l.covers(coverMP3), "%d", at)
		assert.False(t, l.exists(album+"/.jeeves/staging"), "%d", at)
		if err == nil {
			assert.True(t, at > 6, "only %d crash points", at)
			break
		}
	}
}

func TestANameThatWasTakenStopsTheFix(t *testing.T) {
	t.Parallel()
	original := jpg(t, 400, 400, 1)
	l := duo(t)
	l.embed(coverFLAC, front(original))
	before := l.read(coverFLAC)
	// Another program writes one between the review and the change.
	cmd := l.env("JEEVES_RUN_AT=adding:printf other > \"$1\"", "fix", "--yes")
	out, err := cmd.CombinedOutput()
	assert.Error(t, err)
	assert.Contains(t, string(out), "changed since it was read")
	assert.Equal(t, "other", l.read(album+"/cover.jpg"))
	assert.Equal(t, before, l.read(coverFLAC))
}

func TestOtherPicturesAreRemovedWhenThereIsACover(t *testing.T) {
	t.Parallel()
	l := duo(t)
	back := pngImage(t, 100, 100, 1)
	pictures := []pic{{"Back Cover", "", back}, {"Other", "mine", back}}
	for _, path := range []string{coverFLAC, coverMP3} {
		l.embed(path, pictures...)
	}
	// Without a cover, they are all there is.
	l.yes()
	l.assertSettled()
	assert.Equal(t, 2, len(l.covers(coverFLAC)))

	// Changing tags doesn't lose them either.
	l.write(coverOver, "[item]\ngenre = \"Jazz\"\n")
	l.fix(".")
	want := []string{
		shown("Back Cover", "image/png", "", back),
		shown("Other", "image/png", "mine", back),
	}
	for _, path := range []string{coverFLAC, coverMP3} {
		assert.Equal(t, want, l.covers(path))
	}
	assert.SliceContains(t, l.tags(coverFLAC), "GENRE=Jazz")

	original := jpg(t, 300, 300, 2)
	l.write(album+"/cover.jpg", original)
	screen := l.ok(".")
	lost := fmt.Sprintf("    - 100x100 PNG, %d bytes\n", len(back))
	for _, name := range []string{"back cover", `picture "mine"`} {
		assert.Contains(t, screen, "  1-01, 1-02 "+name+":\n"+lost)
	}
	l.fix(".")
	for _, path := range []string{coverFLAC, coverMP3} {
		assert.Equal(t, only(original), l.covers(path))
	}
}

// A second front cover isn't used, even if it is the right one.
func TestOnlyOneFrontCoverIsLeft(t *testing.T) {
	t.Parallel()
	l := duo(t)
	first, second := jpg(t, 300, 300, 1), jpg(t, 200, 200, 2)
	for _, path := range []string{coverFLAC, coverMP3} {
		l.embed(path, front(first), front(second))
	}
	l.write(album+"/cover.jpg", second)
	assert.Contains(t, l.ok("."), "extra front cover:\n    - 200x200")
	l.fix(".")
	for _, path := range []string{coverFLAC, coverMP3} {
		assert.Equal(t, only(second), l.covers(path))
	}
}

// A cover that is right already is left as it is.
func TestARightCoverKeepsItsDescription(t *testing.T) {
	t.Parallel()
	l := duo(t)
	cover := jpg(t, 300, 300, 1)
	back := pngImage(t, 50, 50, 2)
	for _, path := range []string{coverFLAC, coverMP3} {
		l.embed(path, pic{"Front Cover", "mine", cover},
			pic{"Back Cover", "", back})
	}
	l.write(album+"/cover.jpg", cover)
	l.fix(".")
	for _, path := range []string{coverFLAC, coverMP3} {
		assert.Equal(t, []string{
			shown("Front Cover", "image/jpeg", "mine", cover),
		}, l.covers(path))
	}
}

// Some programs keep pictures in a FLAC's comments.
func TestPicturesInCommentsAreRead(t *testing.T) {
	t.Parallel()
	l := duo(t)
	old := "COVERART=" + "Y292ZXI="
	run(t, "metaflac", "--set-tag="+old, l.path(coverFLAC))
	l.assertSettled()
	original := jpg(t, 300, 300, 1)
	l.write(album+"/cover.jpg", original)
	assert.Contains(t, l.ok("."), "unreadable image, 5 bytes")
	l.fix(".")
	assert.Equal(t, only(original), l.covers(coverFLAC))
	assert.False(t, slices.Contains(comments(t, l, coverFLAC), old))
}

func TestNoCoverAtAllIsFine(t *testing.T) {
	t.Parallel()
	l := duo(t)
	// Only some names are a cover, and only next to the files.
	for _, name := range []string{
		"scan.jpg", "cover.gif", "cover", "scans/cover.jpg",
	} {
		l.write(album+"/"+name, jpg(t, 100, 100, 1))
	}
	assert.NoError(t, os.Mkdir(l.path(album+"/front.png"), 0o755))
	l.assertSettled()
	assert.Equal(t, 0, len(l.covers(coverMP3)))
}

func TestTracksCanKeepTheirOwnCovers(t *testing.T) {
	t.Parallel()
	l := duo(t)
	large, small := pngImage(t, 1200, 1200, 1), jpg(t, 300, 300, 2)
	back := pngImage(t, 100, 100, 3)
	l.embed(coverFLAC, front(large), pic{"Back Cover", "", back})
	l.embed(coverMP3, front(small))
	l.write(coverOver, "[normalize]\nart = \"track\"\n")
	l.fix(".")
	assert.Equal(t, 1, len(l.covers(coverFLAC)))
	_, config := l.image(coverFLAC)
	assert.Equal(t, 1024, config.Width)
	assert.Equal(t, only(small), l.covers(coverMP3))
	assert.False(t, l.exists(album+"/cover.png"), "there is no album cover")
	assert.False(t, l.exists(album+"/cover.jpg"))

	// The album's cover isn't used, which is worth a warning.
	l.write(album+"/cover.jpg", jpg(t, 400, 400, 4))
	assert.Contains(t, l.warnings(), "cover.jpg isn't used")
	l.assertSettled()

	// A track with only a back cover has no cover.
	l.embed(coverMP3, pic{"Back Cover", "", back})
	l.fix(".")
	assert.Equal(t, 0, len(l.covers(coverMP3)))

	// It can be set for the library, and an item can go back.
	l.write(".jeeves/library.toml", music+"\n[normalize]\nart = \"track\"\n")
	assert.NoError(t, os.Remove(l.path(coverOver)))
	l.assertSettled()
	l.write(coverOver, "[normalize]\nart = \"album\"\n")
	l.fix(".")
	assert.Equal(t, only(jpg(t, 400, 400, 4)), l.covers(coverMP3))

	l.write(coverOver, "[normalize]\nart = \"none\"\n")
	l.broken("art must be one of: album, track")
}

func TestAnUnreadableCoverFileIsAnError(t *testing.T) {
	t.Parallel()
	l := duo(t)
	for _, bad := range []string{
		cutImage(jpg(t, 500, 500, 1)), "not an image", "",
	} {
		l.write(album+"/cover.jpg", bad)
		l.broken("can't read the cover cover.jpg: ")
	}
	assert.NoError(t, os.Remove(l.path(album+"/cover.jpg")))

	assert.NoError(t, os.Symlink("nowhere", l.path(album+"/cover.jpg")))
	l.broken("can't read the cover cover.jpg: ")
	assert.NoError(t, os.Remove(l.path(album+"/cover.jpg")))

	assert.NoError(t, os.Mkdir(l.path(album+"/cover.jpg"), 0o755))
	l.broken("can't read the cover cover.jpg: ")
	assert.NoError(t, os.Remove(l.path(album+"/cover.jpg")))

	skipRoot(t)
	l.write(album+"/cover.jpg", jpg(t, 100, 100, 1))
	chmod(t, l.path(album+"/cover.jpg"), 0)
	out := l.jeeves("fix", "--yes")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "can't read the cover cover.jpg: ")
}

func TestUnreadableEmbeddedCoversAreLeftAlone(t *testing.T) {
	t.Parallel()
	bads := []string{"not an image", cutImage(jpg(t, 500, 500, 1))}
	back := pngImage(t, 100, 100, 3)
	for i, path := range []string{coverFLAC, coverMP3} {
		l, bad := duo(t), bads[i]
		l.embed(path, front(bad), pic{"Back Cover", "", back})
		before := l.covers(path)
		name := path[strings.LastIndex(path, "/")+1:]
		for _, art := range []string{"album", "track"} {
			// Other changes don't lose the pictures either.
			l.write(coverOver, fmt.Sprintf("[item]\ngenre = \"For %s\"\n"+
				"[normalize]\nart = %q\n", art, art))
			l.fix(".")
			assert.Equal(t, before, l.covers(path))
			warnings := l.warnings()
			assert.Contains(t, warnings, name)
			assert.Contains(t, warnings, "can't be read: ")
			assert.NotContains(t, warnings, "cover.jpg")
		}
		assert.False(t, l.exists(album+"/cover.jpg"))

		// A cover file settles it, and the review shows what is replaced.
		l.write(coverOver, "")
		original := jpg(t, 300, 300, 1)
		l.write(album+"/cover.jpg", original)
		assert.Contains(t, l.ok("."), fmt.Sprintf(", %d bytes\n", len(bad)))
		l.fix(".")
		assert.Equal(t, only(original), l.covers(path))
	}
}

func TestUnreadableCoversLoseToReadableOnes(t *testing.T) {
	t.Parallel()
	l := duo(t)
	good := jpg(t, 300, 300, 1)
	// The largest, going by its header.
	l.embed(coverFLAC, front(cutImage(jpg(t, 900, 900, 1))))
	l.embed(coverMP3, front(good))
	l.write(album+"/folder.png", "not an image")
	warnings := l.warnings()
	for _, from := range []string{
		"folder.png", "the cover in 01. So What.flac",
	} {
		assert.Contains(t, warnings, from+" isn't used, since it can't be read: ")
	}
	assert.Contains(t, l.ok("."), "    - 900x900 JPEG, ")
	l.yes()
	assert.Equal(t, good, l.read(album+"/cover.jpg"))
	assert.Equal(t, "not an image", l.read(album+"/folder.png"))
	for _, path := range []string{coverFLAC, coverMP3} {
		assert.Equal(t, only(good), l.covers(path))
	}
}

func TestFilesNamedLikeACoverCanBecomeIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, image, made string }{
		{"Folder.JPG", jpg(t, 500, 500, 2), "cover.jpg"},
		{"cover.jpeg", jpg(t, 500, 500, 2), "cover.jpg"},
		// Its content says what it is.
		{"front.jpg", pngImage(t, 500, 500, 2), "cover.png"},
		{"ALBUM.png", pngImage(t, 600, 500, 2), "cover.png"},
		{"art.Jpeg", jpg(t, 500, 500, 2), "cover.jpg"},
	} {
		l := duo(t)
		// It wins the tie.
		l.embed(coverFLAC, front(jpg(t, 500, 500, 1)))
		l.write(album+"/"+c.name, c.image)
		l.write(album+"/scan.jpg", jpg(t, 900, 900, 3))
		l.fix(".")
		assert.Equal(t, c.image, l.read(album+"/"+c.made), "%s", c.name)
		assert.Equal(t, c.image, l.read(album+"/"+c.name), "%s", c.name)
		assert.Equal(t, l.covers(coverFLAC), l.covers(coverMP3))
		if c.made == "cover.jpg" {
			assert.Equal(t, only(c.image), l.covers(coverFLAC))
		}
	}

	// A larger embedded one wins.
	l := duo(t)
	large := jpg(t, 501, 501, 1)
	l.embed(coverMP3, front(large))
	l.write(album+"/folder.jpg", jpg(t, 900, 500, 2))
	l.fix(".")
	assert.Equal(t, large, l.read(album+"/cover.jpg"))
}

// Cover.JPG is the cover file itself, also where letter case matters.
func TestACoverFileInOtherLetterCaseIsNotCopied(t *testing.T) {
	t.Parallel()
	l := duo(t)
	original := jpg(t, 300, 300, 1)
	l.write(album+"/Cover.JPG", original)
	l.write(album+"/folder.jpg", jpg(t, 900, 900, 2))
	l.fix(".")
	entries, err := os.ReadDir(l.path(album))
	assert.NoError(t, err)
	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(strings.ToLower(entry.Name()), "cover") {
			names = append(names, entry.Name())
		}
	}
	assert.Equal(t, []string{"Cover.JPG"}, names)
	assert.Equal(t, only(original), l.covers(coverFLAC))
}

func TestTwoCoverFilesAreAnError(t *testing.T) {
	t.Parallel()
	l := duo(t)
	l.write(album+"/cover.jpg", jpg(t, 100, 100, 1))
	l.write(album+"/cover.png", pngImage(t, 100, 100, 1))
	l.broken("delete one of cover.jpg and cover.png")
}

func TestCoversAreNotFieldsToSet(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write(coverOver, "[item]\ncover = \"x\"\n")
	l.broken("cover can't be set here")
	l.write(coverOver, "[names]\ncover = \"x\"\n")
	l.broken("cover can't be set here")
	l.write(coverOver, "")
	l.write(".jeeves/library.toml",
		strings.Replace(music, "{{ title }}", "{{ cover }}", 1))
	out := l.jeeves("status")
	assert.Contains(t, out.stderr, "unknown field: cover")
}

// coverRip is a rip of two tagged FLACs, which becomes A/Album.
func coverRip(t *testing.T) library {
	t.Helper()
	l := newLibrary(t, music)
	l.flac("../rip/1.flac", 1, named(1))
	l.flac("../rip/2.flac", 2, named(2))
	return l
}

const ripped = "A/Album/"

func (l library) imports() output {
	l.t.Helper()
	before := l.input()
	out := l.jeeves(keepImport...)
	assert.Equal(l.t, 0, out.code, "%s%s", out.stdout, out.stderr)
	assert.Equal(l.t, before, l.input(), "the input is left alone")
	return out
}

func (l library) assertOnly(cover string) {
	l.t.Helper()
	for _, name := range []string{"01. T1.flac", "02. T2.flac"} {
		assert.Equal(l.t, only(cover), l.covers(ripped+name), "%s", name)
	}
}

func TestImportEmbedsCovers(t *testing.T) {
	t.Parallel()
	cover := jpg(t, 300, 300, 2)
	l := coverRip(t)
	l.write("../rip/cover.jpg", cover)
	out := l.imports()
	assert.Contains(t, out.stdout, "  cover:\n    + 300x300 JPEG")
	// A cover file that is kept as it is isn't a change.
	assert.NotContains(t, out.stdout, "cover.jpg:")
	l.assertOnly(cover)
	assert.Equal(t, cover, l.read(ripped+"cover.jpg"))
	l.assertSettled()

	// Without a cover file, the one that is embedded becomes it.
	large := pngImage(t, 500, 400, 1)
	l = coverRip(t)
	l.embed("../rip/1.flac", front(large))
	out = l.imports()
	assert.Contains(t, out.stdout, "  cover.png:\n    + 500x400 PNG")
	assert.Contains(t, out.stdout, "from the cover in 1.flac\n")
	assert.Equal(t, large, l.read(ripped+"cover.png"))
	l.assertSettled()

	// One that can't be read is left alone, unless there is another.
	l = coverRip(t)
	l.embed("../rip/1.flac", front("not an image"))
	before := l.covers("../rip/1.flac")
	out = l.imports()
	assert.Contains(t, out.stderr,
		"the cover in 1.flac isn't used, since it can't be read")
	assert.Equal(t, before, l.covers(ripped+"01. T1.flac"))
	l.assertSettled()

	l = coverRip(t)
	l.embed("../rip/1.flac", front("not an image"))
	l.write("../rip/Folder.jpg", cover)
	l.imports()
	l.assertOnly(cover)
	assert.Equal(t, cover, l.read(ripped+"cover.jpg"))
	assert.False(t, l.exists(ripped+"Folder.jpg"), "it is the cover file now")
}

// The input's own cover file is only the first candidate.
func TestImportsCoverFileCanLose(t *testing.T) {
	t.Parallel()
	small, large := jpg(t, 100, 100, 1), pngImage(t, 500, 500, 2)
	l := coverRip(t)
	l.write("../rip/Cover.JPG", small)
	l.write("../rip/front.png", large)
	l.write("../rip/folder.jpg", small)
	out := l.imports()
	// What isn't copied is shown.
	assert.Contains(t, out.stdout, fmt.Sprintf(
		"  Cover.JPG:\n    - 100x100 JPEG, %d bytes\n", len(small)))
	assert.Contains(t, out.stdout, fmt.Sprintf(
		"  front.png:\n    - 500x500 PNG, %d bytes\n", len(large)))
	assert.NotContains(t, out.stdout, "folder.jpg:")
	assert.False(t, l.exists(ripped+"Cover.JPG"))
	assert.False(t, l.exists(ripped+"front.png"))
	assert.Equal(t, large, l.read(ripped+"cover.png"))
	assert.Equal(t, small, l.read(ripped+"folder.jpg"))
	l.assertSettled()

	// A damaged one with readable dimensions is replaced, with a warning.
	cut := cutImage(small)
	l = coverRip(t)
	l.write("../rip/cover.jpg", cut)
	l.write("../rip/front.png", large)
	out = l.imports()
	assert.Contains(t, out.stderr,
		"cover.jpg can't be read, and is replaced by a larger image: ")
	assert.Equal(t, large, l.read(ripped+"cover.png"))
	assert.False(t, l.exists(ripped+"cover.jpg"))

	// One that would win is an error.
	l = coverRip(t)
	l.write("../rip/cover.jpg", cutImage(large))
	refusedImport(t, l, "can't read the cover cover.jpg: ")
	l = coverRip(t)
	l.write("../rip/cover.jpg", "not an image")
	l.write("../rip/front.png", large)
	refusedImport(t, l, "can't read the cover cover.jpg: ")
	l = coverRip(t)
	l.write("../rip/cover.jpg/scan.jpg", small)
	refusedImport(t, l, "can't read the cover cover.jpg: ")
	l = coverRip(t)
	l.write("../rip/cover.jpg", small)
	l.write("../rip/cover.png", large)
	refusedImport(t, l, "delete one of cover.jpg and cover.png")
}

func TestImportWithTrackArtKeepsEachCover(t *testing.T) {
	t.Parallel()
	l := coverRip(t)
	l.write(".jeeves/library.toml", music+"\n[normalize]\nart = \"track\"\n")
	one, two := jpg(t, 100, 100, 1), jpg(t, 200, 200, 2)
	cut := cutImage(jpg(t, 100, 100, 3))
	l.embed("../rip/1.flac", front(one))
	l.embed("../rip/2.flac", front(two))
	// Not decoded, since it isn't used.
	l.write("../rip/cover.jpg", cut)
	out := l.imports()
	assert.Contains(t, out.stderr, "cover.jpg isn't used")
	assert.Equal(t, only(one), l.covers(ripped+"01. T1.flac"))
	assert.Equal(t, only(two), l.covers(ripped+"02. T2.flac"))
	assert.Equal(t, cut, l.read(ripped+"cover.jpg"))
}

func TestAKillWhileImportingACoverLeavesAllOrNothing(t *testing.T) {
	t.Parallel()
	original := pngImage(t, 300, 300, 1)
	pristine := coverRip(t)
	pristine.embed("../rip/1.flac", front(original))
	for at := 1; ; at += stride(1) {
		l := pristine.copy(t)
		before := l.input()
		cmd := l.env("JEEVES_CRASH_AT="+strconv.Itoa(at), keepImport...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			status := cmd.ProcessState.Sys().(syscall.WaitStatus)
			assert.Equal(t, syscall.SIGKILL, status.Signal(), "%d: %s", at, out)
		}
		assert.Equal(t, before, l.input(), "%d", at)
		if !l.exists("A/Album") {
			l.imports()
		}
		l.assertSettled()
		assert.Equal(t, original, l.read(ripped+"cover.png"), "%d", at)
		if err == nil {
			assert.True(t, at > 6, "only %d crash points", at)
			break
		}
	}
}

// With art = "track", the only copy of each cover is the one in the file.
func TestPicturesOfPCMAreCarriedOver(t *testing.T) {
	t.Parallel()
	cover := jpg(t, 200, 200, 1)
	back := pngImage(t, 100, 100, 2)
	for _, name := range []string{"1.wav", "1.aiff"} {
		for _, art := range []string{"album", "track"} {
			l := newLibrary(t, music+"\n[normalize]\nart = \""+art+"\"\n")
			l.audio("../rip/"+name, cd, 1)
			l.setTags("../rip/"+name, named(1))
			l.embed("../rip/"+name, front(cover), pic{"Back Cover", "", back})
			out := l.imports()
			assert.Contains(t, out.stdout, "back cover")
			assert.Equal(t, only(cover), l.covers(ripped+"01. T1.flac"),
				"%s %s", name, art)
			l.assertSettled()
			assert.Equal(t, art == "album", l.exists(ripped+"cover.jpg"))
		}

		// Without a cover, the file keeps its pictures.
		l := newLibrary(t, music)
		l.audio("../rip/"+name, cd, 1)
		l.setTags("../rip/"+name, named(1))
		pictures := []pic{
			{"Back Cover", "a | b", back}, {"Front Cover", "", "not an image"},
		}
		l.embed("../rip/"+name, pictures...)
		want := l.covers("../rip/" + name)
		l.imports()
		assert.Equal(t, want, l.covers(ripped+"01. T1.flac"), "%s", name)
		l.assertSettled()
	}
}

// compactTags appends an ID3v2.4 tag without padding, which TagLib would add,
// as a chunk of a WAV or AIFF.
func (l library) compactTags(path string, pictures ...pic) {
	l.t.Helper()
	synchsafe := func(n int) []byte {
		return []byte{byte(n >> 21 & 127), byte(n >> 14 & 127),
			byte(n >> 7 & 127), byte(n & 127)}
	}
	frame := func(id, body string) string {
		return id + string(synchsafe(len(body))) + "\x00\x00" + body
	}
	frames := ""
	for id, value := range map[string]string{
		"TALB": "Album", "TPE2": "A", "TIT2": "T1", "TRCK": "1",
	} {
		frames += frame(id, "\x00"+value)
	}
	types := map[string]string{"Front Cover": "\x03", "Back Cover": "\x04"}
	for _, p := range pictures {
		frames += frame("APIC",
			"\x00image/jpeg\x00"+types[p.kind]+p.desc+"\x00"+p.data)
	}
	tag := "ID3\x04\x00\x00" + string(synchsafe(len(frames))) + frames

	data := []byte(l.read(path))
	order, id := binary.AppendByteOrder(binary.LittleEndian), "id3 "
	if string(data[:4]) == "FORM" {
		order, id = binary.BigEndian, "ID3 "
	}
	data = append(order.AppendUint32(append(data, id...),
		uint32(len(tag))), tag...)
	if len(tag)%2 == 1 {
		data = append(data, 0)
	}
	order.AppendUint32(data[:4], uint32(len(data)-8))
	l.write(path, string(data))
}

// The size of a picture in a FLAC has 24 bits. flac keeps a WAV's tags and
// pictures in one chunk of at most 16 MiB, so only a compact tag holds one
// that is too large.
func TestPicturesThatAFLACCannotHold(t *testing.T) {
	t.Parallel()
	const most = 1<<24 - 1024
	sized := func(size int) string {
		image := jpg(t, 100, 100, 1)
		return image + strings.Repeat("\x00", size-len(image))
	}
	large, fits := sized(most+1), sized(most)
	for _, name := range []string{"1.wav", "1.aiff"} {
		rip := func(art string, pictures ...pic) library {
			l := newLibrary(t, music+"\n[normalize]\nart = \""+art+"\"\n")
			l.audio("../rip/"+name, cd, 1)
			l.compactTags("../rip/"+name, pictures...)
			return l
		}
		// The original becomes the cover file, and the copy is smaller.
		l := rip("album", front(large))
		l.imports()
		assert.True(t, l.read(ripped+"cover.jpg") == large)
		covers := l.covers(ripped + "01. T1.flac")
		assert.Equal(t, 1, len(covers))
		assert.NotEqual(t, only(large), covers)
		l.assertSettled()

		refusedImport(t, rip("track", front(large)), fmt.Sprintf(
			"%s: its front cover takes %d bytes, but a FLAC can only hold %d",
			name, most+1, most))
		l = rip("track", front(fits))
		l.imports()
		assert.Equal(t, only(fits), l.covers(ripped+"01. T1.flac"))
		// Without a cover, the file keeps its pictures.
		refusedImport(t, rip("album", pic{"Back Cover", "", large}),
			name+": its back cover takes")
	}
}

func TestAnUnusableCoverOffersTheEditor(t *testing.T) {
	t.Parallel()
	l, s := plainRip(t), newServer(t)
	// Readable going by its header, so track art has no need of it.
	l.write("../rip/cover.jpg", cutImage(jpg(t, 500, 500, 1)))
	out := s.typeWith(l, importAsking, "\ny\n",
		appendText("[normalize]\nart = \"track\""))
	assert.Contains(t, out, "can't read the cover cover.jpg")
	assert.Contains(t, out, "Edit the overrides? [Y/n]")
	assert.Contains(t, out, "imported "+target+"\n")
}

func TestEditAndUpdateEmbedTheCover(t *testing.T) {
	t.Parallel()
	cover := jpg(t, 300, 300, 1)
	l := duo(t)
	l.write(album+"/cover.jpg", cover)
	out := l.env("VISUAL="+l.editorScript(
		appendText("[item]\ngenre = \"Jazz\"")), "edit", "--yes", album)
	printed, err := out.CombinedOutput()
	assert.NoError(t, err, "%s", printed)
	assert.Contains(t, string(printed), "cover:\n")
	for _, path := range []string{coverFLAC, coverMP3} {
		assert.Equal(t, only(cover), l.covers(path))
	}
	l.assertSettled()

	s := newServer(t)
	l = rip(t)
	s.run(l, importRip...)
	l.write(target+"/cover.jpg", cover)
	s.set(releaseID, strings.ReplaceAll(release, `"First"`, `"Opening"`))
	assert.Contains(t, s.run(l, "update", "--yes"), "cover:\n")
	assert.Equal(t, only(cover), l.covers(target+"/1.01. Opening.flac"))
	l.assertSettled()
}

func TestAFrontCoverInACommentCanBecomeTheCoverFile(t *testing.T) {
	t.Parallel()
	l := duo(t)
	cover := pngImage(t, 40, 40, 1)
	// The body of a picture block: the type, MIME type, description, size,
	// and data.
	number := func(data []byte, n int) []byte {
		return binary.BigEndian.AppendUint32(data, uint32(n))
	}
	block := append(number(number(nil, 3), 9), "image/png"...)
	block = append(number(block, 0), make([]byte, 16)...)
	block = append(number(block, len(cover)), cover...)
	comment := "METADATA_BLOCK_PICTURE=" +
		base64.StdEncoding.EncodeToString(block)
	run(t, "metaflac", "--set-tag="+comment, l.path(coverFLAC))
	l.fix(".")
	assert.Equal(t, cover, l.read(album+"/cover.png"))
	assert.False(t, slices.Contains(comments(t, l, coverFLAC), comment))
	assert.Equal(t, l.covers(coverFLAC), l.covers(coverMP3))
}

func TestADamagedNewCoverFileStopsBeforeTheOriginalGoes(t *testing.T) {
	t.Parallel()
	original := pngImage(t, 400, 400, 1)
	l := duo(t)
	l.embed(coverFLAC, front(original))
	before := l.read(coverFLAC)
	cmd := l.env("JEEVES_RUN_AT=written:printf x > \"$1\"", "fix", "--yes")
	out, err := cmd.CombinedOutput()
	assert.Error(t, err, "%s", out)
	assert.Contains(t, string(out), "didn't read back as written")
	assert.False(t, l.exists(album+"/cover.png"))
	assert.Equal(t, before, l.read(coverFLAC))
	l.yes()
	assert.Equal(t, original, l.read(album+"/cover.png"))

	l = coverRip(t)
	l.write("../rip/front.png", original)
	cmd = l.env("JEEVES_RUN_AT=written:case \"$1\" in *cover.png) "+
		"printf x > \"$1\";; esac", keepImport...)
	out, err = cmd.CombinedOutput()
	assert.Error(t, err, "%s", out)
	assert.Contains(t, string(out), "didn't read back as written")
	assert.False(t, l.exists(ripped))
}

func TestEveryFrontCoverCanBecomeTheCoverFile(t *testing.T) {
	t.Parallel()
	small, large := jpg(t, 200, 200, 1), jpg(t, 900, 900, 2)
	broken := cutImage(jpg(t, 950, 950, 3))[:40]
	for name, pictures := range map[string][2][]pic{
		"a larger second one": {{front(small), front(large)}, nil},
		"an unreadable first one": {
			{front(broken), front(large)}, {front(small)}},
		"nothing else": {{front(broken), front(large)}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := duo(t)
			l.embed(coverFLAC, pictures[0]...)
			l.embed(coverMP3, pictures[1]...)
			l.yes()
			assert.True(t, l.read(album+"/cover.jpg") == large)
			assert.Equal(t, only(large), l.covers(coverFLAC))
			assert.Equal(t, only(large), l.covers(coverMP3))
			l.assertSettled()
		})
	}
}

func TestALibraryPathWithABar(t *testing.T) {
	t.Parallel()
	l := duo(t)
	moved := filepath.Join(filepath.Dir(l.root), "a|b")
	assert.NoError(t, os.Rename(l.root, moved))
	l.root = moved
	cover := jpg(t, 300, 300, 1)
	l.write(album+"/cover.jpg", cover)
	l.yes()
	assert.Equal(t, only(cover), l.covers(coverFLAC))
	l.assertSettled()
}

func TestACoverThatIsAPipe(t *testing.T) {
	t.Parallel()
	l := duo(t)
	assert.NoError(t, unix.Mkfifo(l.path(album+"/cover.jpg"), 0o644))
	for _, args := range [][]string{{"fix", "--yes"}, {"status"}} {
		out := l.jeeves(args...)
		assert.Equal(t, 1, out.code, "%s", out.stdout)
		assert.Contains(t, out.stderr, "can't read the cover cover.jpg: ")
		assert.Contains(t, out.stderr, "not a regular file")
	}

	l = duo(t)
	assert.NoError(t, unix.Mkfifo(l.path(album+"/front.jpg"), 0o644))
	assert.Contains(t, l.warnings(), "front.jpg isn't used")
}

func TestAnImageThatChangesDuringAnImport(t *testing.T) {
	t.Parallel()
	l := coverRip(t)
	l.write("../rip/front.png", pngImage(t, 400, 400, 1))
	front := filepath.Join(filepath.Dir(l.root), "rip/front.png")
	cmd := l.env("JEEVES_RUN_AT=copied:printf x >> '"+front+"'", keepImport...)
	out, err := cmd.CombinedOutput()
	assert.Error(t, err, "%s", out)
	assert.Contains(t, string(out),
		"error: "+front+": changed since it was read")
	assert.False(t, l.exists(ripped))
}
