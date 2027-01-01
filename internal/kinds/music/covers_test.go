//go:build testhooks

package music_test

// Which cover the files of an album embed, and what becomes the cover file.

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
	"golang.org/x/sys/unix"

	"github.com/belak/jeeves/internal/core"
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

func jpg(width, height, seed int) string {
	var out bytes.Buffer
	if err := jpeg.Encode(&out, picture(width, height, seed), nil); err != nil {
		panic(err)
	}
	return out.String()
}

func pngImage(width, height, seed int) string {
	var out bytes.Buffer
	if err := png.Encode(&out, picture(width, height, seed)); err != nil {
		panic(err)
	}
	return out.String()
}

// cut has a readable header, but not all of its content.
func cut(image string) string { return image[:len(image)/2] }

// padded is a valid JPEG of this many bytes.
func padded(size int) string {
	image := jpg(100, 100, 1)
	return image + strings.Repeat("\x00", size-len(image))
}

// most is how many bytes a picture in a FLAC can take.
const most = 1<<24 - 1024

type files = map[string]string

// assertCovers checks that both files embed the same cover and nothing else:
// this very JPEG, or one of this size.
func (l library) assertCovers(want, size string) {
	l.t.Helper()
	covers := l.covers(oneFLAC)
	assert.Equal(l.t, covers, l.covers(twoMP3))
	if want != "" {
		assert.Equal(l.t, only(want), covers)
		return
	}
	assert.Equal(l.t, 1, len(covers))
	assert.HasPrefix(l.t, covers[0], "Front Cover, image/jpeg, ")
	data, err := l.kind.Read(l.path(oneFLAC))
	assert.NoError(l.t, err)
	assert.HasPrefix(l.t, data.Fields["cover"].(core.Data).Label, size+" JPEG")
}

// commented is a cover as some programs keep it in a FLAC's comments.
func commented(cover string) string {
	number := func(data []byte, n int) []byte {
		return binary.BigEndian.AppendUint32(data, uint32(n))
	}
	// The type, MIME type, description, size, and data.
	block := append(number(number(nil, 3), 9), "image/png"...)
	block = append(number(block, 0), make([]byte, 16)...)
	block = append(number(block, len(cover)), cover...)
	return "METADATA_BLOCK_PICTURE=" + base64.StdEncoding.EncodeToString(block)
}

func TestTheCoverOfAnAlbum(t *testing.T) {
	t.Parallel()
	small, other := jpg(300, 300, 1), jpg(200, 200, 2)
	square, wide := pngImage(800, 800, 2), jpg(1600, 700, 1)
	tie, tiePNG := jpg(500, 500, 2), pngImage(500, 500, 2)
	large, broken := jpg(900, 900, 2), cut(jpg(950, 950, 3))[:40]
	huge := small + strings.Repeat("\x00", 17<<20-len(small))
	fits := padded(most)
	for name, c := range map[string]struct {
		flac, mp3 []pic
		files     files // beside them
		// cover is what both embed, or size is that of a copy.
		cover, size string
		made        files // what is added beside them
	}{
		"a cover file": {files: files{"cover.jpg": small}, cover: small},
		"a cover file, although others are larger": {
			flac:  []pic{front(large)},
			files: files{"Cover.JPG": small, "folder.jpg": large}, cover: small},
		"a large cover file": {
			files: files{"cover.jpg": jpg(1500, 1200, 1)}, size: "1024x819"},
		"a PNG": {files: files{"cover.png": pngImage(200, 100, 3)},
			size: "200x100"},
		"too many bytes":       {files: files{"cover.jpg": huge}, size: "300x300"},
		"as many bytes as fit": {files: files{"cover.jpg": fits}, cover: fits},

		// The wide one has more pixels, but its shorter side is shorter.
		"the largest one that is embedded": {
			flac: []pic{front(wide)}, mp3: []pic{front(square)},
			size: "800x800", made: files{"cover.png": square}},
		"the first of equal ones": {
			flac: []pic{front(tie)}, mp3: []pic{front(jpg(900, 500, 2))},
			cover: tie, made: files{"cover.jpg": tie}},
		"a file named like a cover, in a tie": {
			flac: []pic{front(jpg(500, 500, 1))}, files: files{
				"Folder.JPG": tie, "scan.jpg": large},
			cover: tie, made: files{"cover.jpg": tie}},
		// Its content says what it is.
		"a file with a wrong extension": {
			files: files{"front.jpg": tiePNG},
			size:  "500x500", made: files{"cover.png": tiePNG}},
		"a larger one than the file": {
			mp3: []pic{front(tie)}, files: files{"art.jpeg": small},
			cover: tie, made: files{"cover.jpg": tie}},
		"a second front cover": {
			flac:  []pic{front(small), front(large)},
			cover: large, made: files{"cover.jpg": large}},
		"a second one after a damaged one": {
			flac: []pic{front(broken), front(large)}, mp3: []pic{front(small)},
			cover: large, made: files{"cover.jpg": large}},
		"a readable one, although a damaged one is larger": {
			flac: []pic{front(cut(large))}, mp3: []pic{front(small)},
			files: files{"folder.png": "not an image"},
			cover: small, made: files{"cover.jpg": small}},

		"instead of other pictures": {
			flac:  []pic{back(other), {"Other", "mine", other}},
			mp3:   []pic{back(other)},
			files: files{"cover.jpg": small}, cover: small},
		"instead of a wrong one before the right one": {
			flac:  []pic{front(other), front(small)},
			mp3:   []pic{front(other), front(small)},
			files: files{"cover.jpg": small}, cover: small},
	} {
		t.Run(name, func(t *testing.T) {
			// The limits on a picture's bytes take 16 MB ones.
			if testing.Short() && (name == "too many bytes" ||
				name == "as many bytes as fit") {
				t.Skip("large pictures")
			}
			t.Parallel()
			l := duo(t)
			l.embed(oneFLAC, c.flac...)
			l.embed(twoMP3, c.mp3...)
			want := files{}
			for name, content := range c.files {
				l.write(item+"/"+name, content)
				want[name] = content
			}
			for name, content := range c.made {
				want[name] = content
			}
			l.fix()
			l.assertCovers(c.cover, c.size)
			assertSame(t, want, l.images())
		})
	}
}

func TestTheReviewShowsCovers(t *testing.T) {
	t.Parallel()
	l := duo(t)
	old, extra, small := jpg(800, 800, 1), pngImage(100, 100, 1), jpg(600, 500, 2)
	l.embed(oneFLAC, front(old), back(extra))
	l.write(item+"/cover.jpg", small)
	screen := l.review()
	for _, want := range []string{
		fmt.Sprintf("  1-01 cover:\n    - 800x800 JPEG, %d bytes\n"+
			"    + 600x500 JPEG, %d bytes\n", len(old), len(small)),
		fmt.Sprintf("  1-02 cover:\n    + 600x500 JPEG, %d bytes\n", len(small)),
		fmt.Sprintf("  1-01 back cover:\n    - 100x100 PNG, %d bytes\n",
			len(extra)),
	} {
		assert.Contains(t, screen, want)
	}

	l = duo(t)
	l.embed(twoMP3, front(old))
	l.write(item+"/folder.jpg", small)
	screen = l.review()
	assert.Contains(t, screen, fmt.Sprintf("  cover.jpg:\n    + 800x800 JPEG, "+
		"%d bytes, from the cover in 02. T2.mp3\n", len(old)))
	assert.Contains(t, screen, "cover not used:\n    600x500 JPEG")
}

// Without a cover, any other pictures are all there is.
func TestPicturesStayWithoutACover(t *testing.T) {
	t.Parallel()
	l := duo(t)
	image := pngImage(100, 100, 1)
	for _, path := range []string{oneFLAC, twoMP3} {
		l.embed(path, back(image), pic{"Other", "ünd", image})
	}
	// Only some names are a cover, and only next to the files.
	for _, name := range []string{
		"scan.jpg", "cover.gif", "cover", "scans/cover.jpg",
	} {
		l.write(item+"/"+name, image)
	}
	assert.NoError(t, os.Mkdir(l.path(item+"/front.png"), 0o755))
	l.assertSettled()
	want := []string{shown("Back Cover", "image/png", "", image),
		shown("Other", "image/png", "ünd", image)}
	l.override("[item]\ngenre = \"Jazz\"\n")
	l.fix()
	for _, path := range []string{oneFLAC, twoMP3} {
		assert.Equal(t, want, l.covers(path))
		assert.Equal(t, []string{"Jazz"}, l.tags(path)["GENRE"])
	}
}

func TestARightCoverKeepsItsDescription(t *testing.T) {
	t.Parallel()
	l := duo(t)
	cover := jpg(300, 300, 1)
	for _, path := range []string{oneFLAC, twoMP3} {
		l.embed(path, pic{"Front Cover", "mine", cover}, back(cover))
	}
	l.write(item+"/cover.jpg", cover)
	l.fix()
	for _, path := range []string{oneFLAC, twoMP3} {
		assert.Equal(t, []string{
			shown("Front Cover", "image/jpeg", "mine", cover)}, l.covers(path))
	}
}

func TestCoversInCommentsAreRead(t *testing.T) {
	t.Parallel()
	l := duo(t)
	cover := pngImage(40, 40, 1)
	program(t, "metaflac", "--set-tag="+commented(cover),
		"--set-tag=COVERART=Y292ZXI=", l.path(oneFLAC))
	assert.Contains(t, l.review(), "unreadable image, 5 bytes")
	l.fix()
	assertSame(t, files{"cover.png": cover}, l.images())
	l.assertCovers("", "40x40")
	assert.NotContains(t, program(t, "metaflac", "--export-tags-to=-",
		l.path(oneFLAC)), "Y292ZXI=")
}

func TestTracksCanKeepTheirOwnCovers(t *testing.T) {
	t.Parallel()
	l := duo(t)
	large, small := pngImage(1200, 1200, 1), jpg(300, 300, 2)
	l.embed(oneFLAC, front(large), back(small))
	l.embed(twoMP3, front(small))
	l.settings("art = \"track\"")
	l.fix()
	assert.Equal(t, 1, len(l.covers(oneFLAC)))
	assert.NotEqual(t, only(small), l.covers(oneFLAC))
	assert.Equal(t, only(small), l.covers(twoMP3))
	assertSame(t, files{}, l.images())

	// The album's cover isn't used, which is worth a warning.
	album := jpg(400, 400, 4)
	l.write(item+"/cover.jpg", album)
	assert.Contains(t, l.warnings(), "cover.jpg isn't used")
	l.assertSettled()
	// A track with only a back cover has no cover.
	l.embed(twoMP3, back(small))
	l.fix()
	assert.Equal(t, nil, l.covers(twoMP3))
	// An album can go back.
	l.override("[normalize]\nart = \"album\"\n")
	l.fix()
	l.assertCovers(album, "")
}

func TestUnreadableEmbeddedCoversAreLeftAlone(t *testing.T) {
	t.Parallel()
	for path, bad := range map[string]string{
		oneFLAC: "not an image", twoMP3: cut(jpg(500, 500, 1)),
	} {
		for _, art := range []string{"album", "track"} {
			t.Run(art+filepath.Ext(path), func(t *testing.T) {
				t.Parallel()
				l := duo(t)
				l.embed(path, front(bad), back(jpg(100, 100, 3)))
				before := l.covers(path)
				// Other changes don't lose the pictures either.
				l.override("[item]\ngenre = \"Jazz\"\n" +
					"[normalize]\nart = \"" + art + "\"\n")
				l.fix()
				assert.Equal(t, before, l.covers(path))
				assert.Contains(t, l.warnings(), filepath.Base(path))
				assert.Contains(t, l.warnings(), "can't be read: ")
				assertSame(t, files{}, l.images())
			})
		}
	}
}

func TestCoverFilesThatCannotBeUsed(t *testing.T) {
	t.Parallel()
	const unreadable = "can't read the cover cover.jpg: "
	good := jpg(100, 100, 1)
	cover := item + "/cover.jpg"
	for name, c := range map[string]struct {
		prepare func(library)
		problem string
	}{
		"cut":          {func(l library) { l.write(cover, cut(good)) }, unreadable},
		"not an image": {func(l library) { l.write(cover, "no") }, unreadable},
		"empty":        {func(l library) { l.write(cover, "") }, unreadable},
		"a broken link": {func(l library) {
			assert.NoError(l.t, os.Symlink("nowhere", l.path(cover)))
		}, unreadable},
		"a folder": {func(l library) {
			assert.NoError(l.t, os.Mkdir(l.path(cover), 0o755))
		}, unreadable},
		"a pipe": {func(l library) {
			assert.NoError(l.t, unix.Mkfifo(l.path(cover), 0o644))
		}, unreadable + "not a regular file"},
		"two": {func(l library) {
			l.write(cover, good)
			l.write(item+"/cover.png", pngImage(100, 100, 1))
		}, "delete one of cover.jpg and cover.png"},
		"an override": {func(l library) {
			l.override("[item]\ncover = \"x\"\n")
		}, "cover can't be set here"},
		"an unknown kind of art": {func(l library) {
			l.override("[normalize]\nart = \"none\"\n")
		}, "art must be one of: album, track"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := duo(t)
			c.prepare(l)
			l.assertRefused(c.problem)
		})
	}

	// One that is only named like a cover is no error.
	l := duo(t)
	assert.NoError(t, unix.Mkfifo(l.path(item+"/front.jpg"), 0o644))
	assert.Contains(t, l.warnings(), "front.jpg isn't used")
}

// metaflac splits what it is given at a "|".
func TestALibraryPathWithABar(t *testing.T) {
	t.Parallel()
	l := duo(t)
	moved := l.path("../a|b")
	assert.NoError(t, os.Rename(l.root, moved))
	l.root = moved
	cover := jpg(300, 300, 1)
	l.write(item+"/cover.jpg", cover)
	l.fix()
	l.assertCovers(cover, "")
}

// What the cache says about a cover is only used if the files agree. It can't
// be parallel, since it has a cache of its own.
func TestAWrongCacheEmbedsNothingWrong(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	l := duo(t)
	l.write(item+"/cover.png", pngImage(300, 300, 1))
	l.fix()
	notes, err := filepath.Glob(cache + "/jeeves/notes/*")
	assert.NoError(t, err)
	assert.NotZero(t, notes)
	for _, path := range notes {
		assert.NoError(t, os.WriteFile(
			path, []byte(`"sha256:00 1x1 JPEG, 1 bytes"`), 0o600))
	}
	l.assertSettled()
	l.embed(twoMP3)
	l.fix()
	l.assertCovers("", "300x300")
}

// assertImported checks that both files embed only this cover, and what is
// beside them.
func (l library) assertImported(cover string, beside files) {
	l.t.Helper()
	for _, name := range []string{"01. T1.flac", "02. T2.flac"} {
		assert.Equal(l.t, only(cover), l.covers(item+"/"+name), "%s", name)
	}
	assertSame(l.t, beside, l.images())
}

func TestTheCoverOfAnImport(t *testing.T) {
	t.Parallel()
	small, other, large := jpg(100, 100, 1), jpg(200, 200, 2), jpg(500, 500, 3)
	for name, c := range map[string]struct {
		flac     []pic
		files    files
		archive  string // what the metadata source has, if it is asked
		chosen   string // a file of the user, beside the rip
		cover    string
		beside   files
		warnings []string
	}{
		"its cover file": {
			files: files{"cover.jpg": large, "folder.jpg": small},
			cover: large, beside: files{"cover.jpg": large, "folder.jpg": small}},
		"an embedded one": {flac: []pic{front(large)},
			cover: large, beside: files{"cover.jpg": large}},
		"a larger one than its cover file": {
			files: files{"Cover.JPG": small, "front.jpg": large, "folder.jpg": other},
			cover: large, beside: files{"cover.jpg": large, "folder.jpg": other}},
		"one instead of a damaged one": {
			files: files{"cover.jpg": cut(small), "front.jpg": large},
			cover: large, beside: files{"cover.jpg": large},
			warnings: []string{
				"cover.jpg can't be read, and is replaced by a larger image"}},
		"a file, since the embedded one is damaged": {
			flac:  []pic{front("not an image")},
			files: files{"Folder.jpg": small},
			cover: small, beside: files{"cover.jpg": small},
			warnings: []string{"the cover in 1.flac isn't used"}},

		"the archive's": {archive: large, flac: []pic{front(small)},
			files: files{"cover.jpg": other},
			cover: large, beside: files{"cover.jpg": large}},
		"its cover file, in a tie with the archive": {
			archive: jpg(500, 900, 4), files: files{"cover.jpg": large},
			cover: large, beside: files{"cover.jpg": large}},
		"an embedded one, in a tie with the archive": {
			archive: jpg(500, 900, 4), flac: []pic{front(large)},
			cover: large, beside: files{"cover.jpg": large}},

		"the chosen one, although others are larger": {
			archive: large, flac: []pic{front(large)}, chosen: small,
			files: files{"cover.jpg": large},
			cover: small, beside: files{"cover.jpg": small}},
		"the chosen one, with two cover files": {
			chosen: small, files: files{"cover.jpg": large, "cover.png": "no"},
			cover: small, beside: files{"cover.jpg": small},
			warnings: []string{"cover.png can't be read, and is replaced by " +
				"the chosen cover"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := rip(t)
			asked := 0
			l.kind = source{image: c.archive, asked: &asked}
			l.embed("../rip/1.flac", c.flac...)
			for name, content := range c.files {
				l.write("../rip/"+name, content)
			}
			how := choice{source: c.archive != ""}
			if c.chosen != "" {
				l.write("../mine.jpg", c.chosen)
				how.cover = "../mine.jpg"
			}
			got := l.imports(how)
			l.assertImported(c.cover, c.beside)
			for _, want := range c.warnings {
				assert.Contains(t, got.warnings, want)
			}
			if len(c.warnings) == 0 {
				assert.Equal(t, "", got.warnings)
			}
			if c.chosen != "" || c.archive == "" {
				assert.Equal(t, 0, asked)
			}
		})
	}
}

func TestCoversThatLostAreListed(t *testing.T) {
	t.Parallel()
	small, shared := jpg(200, 200, 1), jpg(300, 250, 2)
	l := rip(t)
	l.write("../rip/cover.jpg", small)
	l.write("../rip/folder.jpg", shared)
	l.embed("../rip/1.flac", front(shared))
	l.embed("../rip/2.flac", front(shared))
	asked := 0
	l.kind = source{image: jpg(400, 400, 3), asked: &asked}
	review := l.imports(choice{source: true}).review
	// The new cover file says which one was used.
	assert.NotContains(t, review, "cover used:")
	assert.Contains(t, review, fmt.Sprintf(
		"  cover not used:\n    300x250 JPEG, %d bytes, from folder.jpg, "+
			"the cover in 1.flac and 1 more\n"+
			"    200x200 JPEG, %d bytes, from cover.jpg\n",
		len(shared), len(small)))

	// The same image from elsewhere didn't lose.
	l.remove(item)
	l.kind = source{image: shared, asked: &asked}
	_, list, _ := strings.Cut(
		l.imports(choice{source: true}).review, "  cover not used:\n")
	assert.HasPrefix(t, list, "    200x200 JPEG")
	assert.NotContains(t, list, "300x250")

	// One that stays as it is isn't a change, so it is said.
	l.remove(item)
	big := jpg(500, 500, 4)
	l.write("../rip/cover.jpg", big)
	assert.Contains(t, l.imports(choice{source: true}).review, fmt.Sprintf(
		"  cover used:\n    500x500 JPEG, %d bytes, from cover.jpg\n"+
			"  cover not used:\n    300x250 JPEG", len(big)))
}

// The file that the user chose isn't copied a second time under its own name.
func TestAnImageOfTheRipCanBeChosen(t *testing.T) {
	t.Parallel()
	own := jpg(200, 200, 3)
	l := rip(t)
	l.write("../rip/cover.jpg", jpg(500, 500, 1))
	l.write("../rip/front.jpg", own)
	l.write("../rip/folder.jpg", own)
	l.imports(choice{cover: "../rip/front.jpg"})
	l.assertImported(own, files{"cover.jpg": own, "folder.jpg": own})
}

func TestChoicesThatCannotBeUsed(t *testing.T) {
	t.Parallel()
	l := rip(t)
	good := jpg(100, 100, 1)
	l.write("../good.jpg", good)
	l.write("../cut.jpg", cut(jpg(500, 500, 1)))
	l.write("../cover.gif", "GIF89a\x01\x00\x01\x00\x00\x00\x00")
	l.write("../synced/.jeeves/library.toml",
		"version = 1\nkind = \"music\"\nsync_from = \"/nowhere\"\n")
	l.write("../synced/deep/cover.jpg", good)
	assert.NoError(t,
		os.Symlink("synced/deep/cover.jpg", l.path("../link.jpg")))
	for cover, problem := range map[string]string{
		"../none.jpg":              "no such file",
		"../library":               "not a regular file",
		"../cut.jpg":               "short Huffman data",
		"../cover.gif":             "not a JPEG or PNG image",
		"../synced/deep/cover.jpg": "is a synced library",
		"../link.jpg":              "is a synced library",
	} {
		l.refusesImport(choice{cover: cover}, problem)
	}
	l.settings("art = \"track\"")
	l.refusesImport(choice{cover: "../good.jpg"}, `art is "track"`)
}

func TestImportRefusesCoverFilesInDoubt(t *testing.T) {
	t.Parallel()
	const unreadable = "can't read the cover cover.jpg: "
	small, large := jpg(100, 100, 1), pngImage(500, 500, 2)
	for problem, all := range map[string][]files{
		unreadable: {
			{"cover.jpg": cut(large)},
			{"cover.jpg": "no", "front.png": large},
			{"cover.jpg/scan.jpg": small},
		},
		"delete one of cover.jpg and cover.png": {
			{"cover.jpg": small, "cover.png": large}},
	} {
		for _, files := range all {
			l := rip(t)
			for name, content := range files {
				l.write("../rip/"+name, content)
			}
			l.refusesImport(choice{}, problem)
		}
	}
}

func TestImportWithTrackArtKeepsEachCover(t *testing.T) {
	t.Parallel()
	l := rip(t)
	l.settings("art = \"track\"")
	one, two := jpg(100, 100, 1), jpg(200, 200, 2)
	l.embed("../rip/1.flac", front(one))
	l.embed("../rip/2.flac", front(two))
	// Not decoded, since it isn't used.
	unused := cut(one)
	l.write("../rip/cover.jpg", unused)
	asked := 0
	l.kind = source{image: two, asked: &asked}
	got := l.imports(choice{source: true})
	assert.Contains(t, got.warnings, "cover.jpg isn't used")
	assert.Equal(t, only(one), l.covers(item+"/01. T1.flac"))
	assert.Equal(t, only(two), l.covers(item+"/02. T2.flac"))
	assertSame(t, files{"cover.jpg": unused}, l.images())
	assert.Equal(t, 0, asked)
}

// update fetches the item's metadata again, and returns the warnings.
func (l library) update() string {
	l.t.Helper()
	opened := l.open()
	update, err := opened.Update(item, "")
	assert.NoError(l.t, err)
	if update.Plan != nil {
		_, err := opened.Apply(update.Plan)
		assert.NoError(l.t, err)
	}
	l.assertSettled()
	return strings.Join(update.Warnings, "\n")
}

// The archive is asked for a cover until there is a cover file.
func TestUpdatingGetsAMissingCover(t *testing.T) {
	t.Parallel()
	offered := jpg(400, 400, 1)
	for _, c := range []struct{ embedded, wins string }{
		{jpg(500, 500, 2), "embedded"}, {jpg(900, 300, 2), "offered"},
		{"", "offered"},
	} {
		// One case shows the rule.
		if testing.Short() && c.wins != "embedded" {
			continue
		}
		l := rip(t)
		asked := 0
		l.kind = source{asked: &asked}
		assert.Equal(t, "", l.imports(choice{source: true}).warnings)
		if c.embedded != "" {
			l.embed(item+"/01. T1.flac", front(c.embedded))
		}
		// Without anything from the archive, files are left to fix.
		before := l.files(item)
		assert.Equal(t, "", l.updateOnly())
		assertSame(t, before, l.files(item))

		// Nothing is made while the archive fails, or it is never asked again.
		l.kind = source{err: errOutage, asked: &asked}
		assert.Contains(t, l.updateOnly(), "retry the download")
		assertSame(t, before, l.files(item))

		l.kind = source{image: offered, asked: &asked}
		l.update()
		want := offered
		if c.wins == "embedded" {
			want = c.embedded
		}
		l.assertImported(want, files{"cover.jpg": want})
		asked = 0
		l.update()
		assert.Equal(t, 0, asked)
	}
}

// updateOnly updates an item that can have something left to fix.
func (l library) updateOnly() string {
	l.t.Helper()
	opened := l.open()
	update, err := opened.Update(item, "")
	assert.NoError(l.t, err)
	assert.Zero(l.t, update.Plan)
	return strings.Join(update.Warnings, "\n")
}

// An import that had to do without the archive says how to ask it again.
func TestAFailedDownloadCanBeRetried(t *testing.T) {
	t.Parallel()
	own := jpg(300, 300, 1)
	for want, beside := range map[string]files{
		"run `jeeves update` on the item": {},
		"rename the item's cover.jpg to front.jpg and run `jeeves update`": {
			"cover.jpg": own},
		"move cover.jpg out of the item and run `jeeves update`": {
			"cover.jpg": own, "Front.jpg": jpg(200, 200, 3)},
	} {
		l := rip(t)
		asked := 0
		l.kind = source{err: errOutage, asked: &asked}
		for name, content := range beside {
			l.write("../rip/"+name, content)
		}
		got := l.imports(choice{source: true})
		assert.Contains(t, got.warnings, want)
		assert.Contains(t, got.warnings, errOutage.Error())
	}
}
