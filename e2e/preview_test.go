//go:build testhooks

package e2e

// Drawing covers in the review, choosing one with import --cover, and listing
// those that weren't chosen.

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

const drawStart = "\x1b_Ga=T,f=100,C=1,r="

var (
	ghostty     = []string{"TERM=xterm-ghostty"}
	otherImport = []string{"import", "--metadata", otherID, "../rip"}
	dryImport   = append([]string{"import", "--dry-run"}, otherImport[1:]...)
)

// drawn is one image as sent to a terminal.
type drawn struct {
	caption      string
	rows, chunks int
	image        image.Image
}

// progress is what shows slow work in a terminal, and is removed again.
var progress = regexp.MustCompile("\r\x1b\\[K([^\r\n\x1b]*\r\x1b\\[K)*")

func still(out string) string { return progress.ReplaceAllString(out, "") }

// split takes what a terminal was sent apart into the images and the text
// around them, and checks every escape sequence.
func split(t *testing.T, out string) ([]drawn, string) {
	t.Helper()
	out = still(out)
	var images []drawn
	var text strings.Builder
	for {
		before, after, found := strings.Cut(out, drawStart)
		if !found {
			break
		}
		number, after, _ := strings.Cut(after, ",")
		rows, err := strconv.Atoi(number)
		assert.NoError(t, err)
		// Room for the image, and back up to where it starts.
		room := strings.Repeat("\n", rows+1) + "\x1b[" + number + "A    "
		assert.HasSuffix(t, before, room)
		before = strings.TrimSuffix(before, room)
		caption := before[strings.LastIndex(before, "\n")+1:]
		text.WriteString(before + "\n")

		var data strings.Builder
		chunks := 0
		for {
			sequence, next, ok := strings.Cut(after, "\x1b\\")
			assert.True(t, ok)
			keys, chunk, _ := strings.Cut(sequence, ";")
			chunks++
			data.WriteString(chunk)
			assert.True(t, len(chunk) <= 4096)
			after = next
			if keys == "q=2,m=0" {
				break
			}
			assert.Equal(t, "q=2,m=1", keys)
			assert.Equal(t, 4096, len(chunk))
			after, ok = strings.CutPrefix(after, "\x1b_G")
			assert.True(t, ok)
		}
		end := "\r\x1b[" + number + "B\n"
		assert.HasPrefix(t, after, end)
		out = strings.TrimPrefix(after, end)
		raw, err := base64.StdEncoding.Strict().DecodeString(data.String())
		assert.NoError(t, err)
		img, err := png.Decode(bytes.NewReader(raw))
		assert.NoError(t, err)
		images = append(images, drawn{caption, rows, chunks, img})
	}
	text.WriteString(out)
	assert.NotContains(t, text.String(), "\x1b")
	return images, text.String()
}

func captions(images []drawn) []string {
	var out []string
	for _, image := range images {
		out = append(out, image.caption)
	}
	return out
}

// noisy has fine detail, so that it stays large when compressed.
func noisy(t *testing.T, side int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, side, side))
	for y := range side {
		for x := range side {
			n := uint32(x*7919+y*104_729) * 2_654_435_761
			img.SetRGBA(x, y, color.RGBA{uint8(n >> 8), uint8(n >> 16),
				uint8(n >> 24), 255})
		}
	}
	var out bytes.Buffer
	assert.NoError(t, png.Encode(&out, img))
	return out.String()
}

func TestASmallCoverIsSentExactly(t *testing.T) {
	t.Parallel()
	cover := pngImage(t, 2, 2, 7)
	l := bare(t, map[string]string{"cover.png": cover})
	out := newServer(t).typedEnv(l, ghostty, "n\n", otherImport...)
	images, _ := split(t, out)
	assert.Equal(t, []string{"  cover.png:"}, captions(images))
	original, err := png.Decode(strings.NewReader(cover))
	assert.NoError(t, err)
	for y := range 2 {
		for x := range 2 {
			assert.Equal(t, color.RGBAModel.Convert(original.At(x, y)),
				color.RGBAModel.Convert(images[0].image.At(x, y)))
		}
	}

	// Only one chunk, just above the question.
	assert.Equal(t, 12, images[0].rows)
	assert.Equal(t, 1, images[0].chunks)
	assert.Contains(t, out,
		"  cover.png:"+strings.Repeat("\n", 13)+"\x1b[12A    "+
			"\x1b_Ga=T,f=100,C=1,r=12,q=2,m=0;iVBORw0KGgo")
	assert.Contains(t, out, "\x1b\\\r\x1b[12B\nImport this? [Y/n/e] ")
}

func TestALargeCoverIsScaledAndSentInChunks(t *testing.T) {
	t.Parallel()
	cover := noisy(t, 1200)
	l := bare(t, map[string]string{"folder.png": cover})
	out := newServer(t).typedEnv(l, ghostty, "y\n", otherImport...)
	images, text := split(t, out)
	// The copy that files embed looks the same, so it isn't drawn too.
	assert.Equal(t, []string{"  cover.png:"}, captions(images))
	assert.Equal(t, image.Rect(0, 0, 480, 480), images[0].image.Bounds())
	assert.True(t, images[0].chunks > 10, "%d", images[0].chunks)
	assert.Contains(t, text, "imported ")
	assert.True(t, l.read(caaItem+"/cover.png") == cover)
	l.assertSettled()
}

func TestWideCoversTakeFewerRows(t *testing.T) {
	t.Parallel()
	l := bare(t, map[string]string{"cover.jpg": jpg(t, 900, 300, 1)})
	out := newServer(t).typedEnv(l, ghostty, "n\n", otherImport...)
	images, _ := split(t, out)
	assert.Equal(t, 6, images[0].rows)
	assert.Equal(t, image.Rect(0, 0, 480, 160), images[0].image.Bounds())
}

func TestOtherTerminalsGetOnlyText(t *testing.T) {
	t.Parallel()
	l := bare(t, map[string]string{"cover.jpg": jpg(t, 300, 300, 1)})
	s := newServer(t)
	run := func(env ...string) string {
		// Whatever the tests run in.
		clean := []string{"TMUX=", "STY=", "ZELLIJ="}
		out := s.typedEnv(l, append(clean, env...), "n\n", otherImport...)
		assert.Contains(t, out, "Import this?")
		return still(out)
	}
	plain := run("TERM=xterm-256color")
	assert.NotContains(t, plain, "\x1b")
	for _, env := range [][]string{
		{"TERM=dumb"},
		{"TERM="},
		// Started from Ghostty.
		{"TERM=tmux-256color", "TERM_PROGRAM=ghostty"},
		{"TERM=alacritty", "TERM_PROGRAM=ghostty"},
		{ghostty[0], "TMUX=/tmp/tmux-501/default,1,0"},
		{ghostty[0], "STY=1.screen"},
		{ghostty[0], "ZELLIJ=0"},
	} {
		assert.Equal(t, plain, run(env...), "%v", env)
	}
	assert.Contains(t, run("TERM=xterm-kitty"), drawStart)

	// Neither does a pipe.
	cmd := s.command(l, dryImport...)
	cmd.Env = append(cmd.Env, ghostty...)
	out, err := cmd.CombinedOutput()
	assert.NoError(t, err, "%s", out)
	assert.NotContains(t, string(out), "\x1b")
}

func TestFixUpdateAndEditShowNewCovers(t *testing.T) {
	t.Parallel()
	l, s := bare(t, nil), newServer(t)
	s.imported(l)
	s.setCover(otherID, pngImage(t, 1100, 1100, 1))
	images, text := split(t, s.typedEnv(l, ghostty, "y\n", "update"))
	assert.Equal(t, []string{"  cover.png:"}, captions(images))
	assert.Contains(t, text, "updated 1 item")

	// Only the embedded copies change.
	l.write(caaItem+"/cover.png", pngImage(t, 500, 500, 2))
	images, text = split(t, s.typedEnv(l, ghostty, "y\n", "fix"))
	assert.Equal(t, []string{"  cover:"}, captions(images))
	assert.Contains(t, text, "fixed 1 item")
	assert.Equal(t, "no changes\n", s.typedEnv(l, ghostty, "", "fix"))

	// Other changes draw nothing.
	l.write(caaItem+"/.jeeves/overrides.toml", "[item]\ngenre = \"Jazz\"\n")
	out := s.typedEnv(l, ghostty, "n\n", "fix")
	assert.Contains(t, out, "Jazz")
	assert.NotContains(t, still(out), "\x1b")

	// An edit draws them too.
	l.write(caaItem+"/cover.png", pngImage(t, 400, 400, 3))
	editor := l.editorScript(appendText("# mine"))
	images, _ = split(t, s.typedEnv(l,
		append([]string{"VISUAL=" + editor}, ghostty...), "n\n",
		"edit", caaItem))
	assert.Equal(t, []string{"  cover:"}, captions(images))
}

// With art = "track", an album can have an image for every file.
func TestOnlySomeOfManyCoversAreDrawn(t *testing.T) {
	t.Parallel()
	l := newLibrary(t, music+"\n[normalize]\nart = \"track\"\n")
	lock := "version = 1\nmetadata = \"none\"\n\n[item]\n" +
		"album = \"Loose\"\nalbumartist = \"Me\"\n"
	for number := 1; number <= 9; number++ {
		name := fmt.Sprintf("0%d. T%d.flac", number, number)
		path := "Me/Loose/" + name
		md5 := l.flac(path, number, nil)
		// Too large to embed as they are, and the last two are the same.
		l.embed(path, front(pngImage(t, 1030, 1030, min(number, 8))))
		lock += fmt.Sprintf("\n[file.\"1-0%d\"]\nname = %q\n"+
			"hash = \"flac-md5:%s\"\ntitle = \"T%d\"\ndisc = 1\n"+
			"number = %d\n", number, name, md5, number, number)
	}
	l.write("Me/Loose/.jeeves/lock.toml", lock)
	images, text := split(t, newServer(t).typedEnv(l, ghostty, "n\n", "fix"))
	var want []string
	for n := 1; n <= 6; n++ {
		want = append(want, fmt.Sprintf("  1-0%d cover:", n))
	}
	assert.Equal(t, want, captions(images))
	assert.Contains(t, text, "\n2 more images not drawn\n")
}

func TestCoversThatLostAreListed(t *testing.T) {
	t.Parallel()
	small, shared := jpg(t, 200, 200, 1), jpg(t, 300, 250, 2)
	l := bare(t, map[string]string{"cover.jpg": small, "folder.jpg": shared})
	l.embed(caaFirst, front(shared))
	l.embed(caaSecond, front(shared))
	s := newServer(t)
	s.setCover(otherID, jpg(t, 400, 400, 3))
	out := s.run(l, dryImport...)
	assert.Contains(t, out, fmt.Sprintf("  cover not used:\n"+
		"    300x250 JPEG, %d bytes, from folder.jpg, the cover in "+
		"01. a.flac and 1 more\n"+
		"    200x200 JPEG, %d bytes, from cover.jpg\n\n",
		len(shared), len(small)))

	// The same image from elsewhere didn't lose.
	s.setCover(otherID, shared)
	_, list, _ := strings.Cut(s.run(l, dryImport...), "  cover not used:\n")
	assert.HasPrefix(t, list, "    200x200 JPEG")
	assert.NotContains(t, list, "300x250")
}

func TestALongListOfLostCoversIsCut(t *testing.T) {
	t.Parallel()
	l := bare(t, nil)
	for i, stem := range []string{"cover", "front", "art", "album"} {
		l.write("../rip/"+stem+".jpg", jpg(t, 100+i, 100+i, 1))
		if i > 0 {
			l.write("../rip/"+stem+".png", pngImage(t, 150+i, 150+i, 1))
		}
	}
	s := newServer(t)
	assert.Contains(t, s.run(l, dryImport...), "\n    1 more (use --all)\n")
	out := s.run(l, append(dryImport, "--all")...)
	assert.NotContains(t, out, "use --all)\n\n")
	assert.Contains(t, out, "bytes, from cover.jpg\n")
}

// chosen imports with --cover.
func chosen(cover string, more ...string) []string {
	args := append([]string{"import", "--cover", cover}, more...)
	return append(args, otherImport[1:]...)
}

func TestAChosenCoverWinsOverLargerOnes(t *testing.T) {
	t.Parallel()
	large := jpg(t, 900, 900, 1)
	// Two cover files and a damaged one don't matter any more.
	for _, other := range []string{jpg(t, 800, 800, 2), "no"} {
		l := bare(t,
			map[string]string{"cover.jpg": large, "cover.png": other})
		l.embed(caaFirst, front(large))
		own := jpg(t, 200, 200, 3)
		l.write("../my cover.jpg", own)
		s := newServer(t)
		s.setCover(otherID, large)

		before := l.input()
		out := s.run(l, chosen("../my cover.jpg", "--yes")...)
		assert.Equal(t, nil, s.coverRequests())
		assert.Contains(t, out, ", from ../my cover.jpg\n")
		_, list, _ := strings.Cut(out, "  cover not used:\n")
		assert.HasPrefix(t, list, "    900x900 JPEG")
		assert.Equal(t, before, l.input())
		assert.Equal(t, own, l.read("../my cover.jpg"))
		l.assertImages(caaItem, map[string]string{"cover.jpg": own})
		l.assertCovers(own)
	}

	// A damaged cover file is only a warning, and so is one of two.
	cut := cutImage(large)
	l := bare(t, map[string]string{"cover.jpg": cut})
	l.write("../own.png", pngImage(t, 200, 200, 1))
	out := newServer(t).run(l, chosen("../own.png", "--yes")...)
	assert.Contains(t, out, "warning: cover.jpg can't be read, and is "+
		"replaced by the chosen cover: ")
}

func TestACoverCanBeChosenWithoutMetadata(t *testing.T) {
	t.Parallel()
	l := coverRip(t)
	l.write("../rip/cover.jpg", jpg(t, 900, 900, 1))
	own := jpg(t, 200, 200, 3)
	l.write("../own.jpg", own)
	s := newServer(t)
	out := s.run(l, "import", "--yes", "--keep-tags",
		"--cover", "../own.jpg", "../rip")
	assert.Contains(t, out, ", from ../own.jpg\n")
	assert.Equal(t, nil, s.requests())
	assert.Equal(t, nil, s.coverRequests())
	assert.Equal(t, own, l.read("A/Album/cover.jpg"))
	l.assertOnly(own)
	l.assertSettled()
}

func TestTheApprovedCoverIsImportedEvenIfItsFileChanges(t *testing.T) {
	t.Parallel()
	approved, later := jpg(t, 200, 200, 3), jpg(t, 300, 300, 4)
	l := bare(t, nil)
	l.write("../own.jpg", approved)
	l.write("../later.jpg", later)
	swap := "cp '" + l.path("../later.jpg") + "' '" + l.path("../own.jpg") + "'"
	out := newServer(t).typed(l, swap, "y\n", chosen("../own.jpg")...)
	assert.Contains(t, out, "imported ")
	assert.Equal(t, later, l.read("../own.jpg"))
	l.assertImages(caaItem, map[string]string{"cover.jpg": approved})
	l.assertCovers(approved)
}

// It isn't copied a second time under its own name.
func TestAnImageOfTheInputCanBeChosen(t *testing.T) {
	t.Parallel()
	own := pngImage(t, 200, 200, 3)
	l := bare(t, map[string]string{
		"cover.jpg": jpg(t, 500, 500, 1), "front.png": own})
	newServer(t).run(l, chosen("../rip/front.png", "--yes")...)
	l.assertImages(caaItem, map[string]string{"cover.png": own})
}

// Also when another file holds the same.
func TestTheChosenFileItselfIsLeftOut(t *testing.T) {
	t.Parallel()
	own := jpg(t, 200, 200, 3)
	for name, kept := range map[string]string{
		"cover.jpg": "front.jpg", "folder.jpg": "front.jpg",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			chosenName := kept
			if name == "cover.jpg" {
				chosenName = "front.jpg"
			}
			l := bare(t, map[string]string{name: own, chosenName: own})
			newServer(t).run(l, chosen("../rip/"+chosenName, "--yes")...)
			want := map[string]string{"cover.jpg": own}
			if name == "folder.jpg" {
				want[name] = own
			}
			l.assertImages(caaItem, want)
		})
	}
}

func TestAChosenCoverThatCannotBeUsedIsAnError(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	refused := func(l library, cover, problem string) {
		t.Helper()
		before := snapshot(t, l.root)
		// Checked before the input, which doesn't exist.
		out := s.fails(l, "import", "--yes", "--cover", cover, "../missing")
		assert.Contains(t, out, cover)
		assert.Contains(t, out, problem)
		assert.Equal(t, before, snapshot(t, l.root))
		assert.Equal(t, nil, s.requests())
		assert.Equal(t, nil, s.coverRequests())
	}
	l := newLibrary(t, music)
	l.write("../cut.jpg", cutImage(jpg(t, 500, 500, 1)))
	l.write("../cover.gif", "GIF89a\x01\x00\x01\x00\x00\x00\x00")
	l.write("../good.jpg", jpg(t, 100, 100, 1))
	l.write("../synced/.jeeves/library.toml",
		"version = 1\nkind = \"music\"\nsync_from = \"/nowhere\"\n")
	l.write("../synced/deep/cover.jpg", jpg(t, 100, 100, 1))
	assert.NoError(t,
		os.Symlink("synced/deep/cover.jpg", l.path("../link.jpg")))
	refused(l, "../none.jpg", "no such file")
	refused(l, "../library", "not a regular file")
	refused(l, "../cut.jpg", "short Huffman data")
	refused(l, "../cover.gif", "not a JPEG or PNG image")
	for _, path := range []string{"../synced/deep/cover.jpg", "../link.jpg"} {
		before := snapshot(t, l.root)
		out := s.fails(l, "import", "--yes", "--cover", path, "../missing")
		assert.Contains(t, out, "is a synced library")
		assert.Equal(t, before, snapshot(t, l.root))
	}

	l = newLibrary(t, music+"\n[normalize]\nart = \"track\"\n")
	l.write("../good.jpg", jpg(t, 100, 100, 1))
	refused(l, "../good.jpg", "art is \"track\"")

	books := strings.Replace(music, `"music"`, `"books"`, 1)
	books = books[:strings.Index(books, "[names]")] +
		"[names]\npath = [\"{{ title }}\"]\nfile = \"{{ title }}\"\n"
	l = newLibrary(t, books)
	l.write("../good.jpg", jpg(t, 100, 100, 1))
	refused(l, "../good.jpg", "this kind of library has no covers")
}

func TestAChosenCoverAndTrackArt(t *testing.T) {
	t.Parallel()
	own := jpg(t, 300, 300, 7)
	const problem = "../own.jpg: can't be the cover, since art is"
	s := newServer(t)
	setArt := func(from, to string) string {
		return "sed -i.old 's/\"" + from + "\"$/\"" + to + "\"/' \"$1\"; " +
			"rm \"$1.old\""
	}

	l := bare(t, nil)
	l.temporary()
	l.write("../own.jpg", own)
	out := s.typeWith(l, chosen("../own.jpg"), "e\ny\ny\n",
		appendText("[normalize]\nart = \"track\""), setArt("track", "album"))
	assert.Equal(t, 1, strings.Count(out, problem), "%s", out)
	l.assertCovers(own)
	assert.Equal(t, nil, s.coverRequests())

	// The library's setting can be overridden too.
	l = bare(t, nil)
	l.write(".jeeves/library.toml", music+"\n[normalize]\nart = \"track\"\n")
	l.temporary()
	l.write("../own.jpg", own)
	out = s.typeWith(l, chosen("../own.jpg"), "y\ny\n",
		appendText("[normalize]\nart = \"album\""))
	assert.Equal(t, 1, strings.Count(out, problem), "%s", out)
	l.assertCovers(own)
}

func TestTurningDownACoverSaysHowToChooseOne(t *testing.T) {
	t.Parallel()
	const help = "help: choose another cover with --cover FILE"
	l, s := bare(t, nil), newServer(t)
	assert.NotContains(t, s.typed(l, "", "n\n", otherImport...), "help:")
	l.write("../rip/cover.jpg", jpg(t, 300, 300, 1))
	assert.Contains(t, s.typed(l, "", "n\n", otherImport...), help)
	assert.NotContains(t, s.run(l, dryImport...), "help:")
	out := s.typed(l, "", "n\n", chosen("../rip/cover.jpg")...)
	assert.NotContains(t, out, "help:")
}

// Problems with the input's cover files are only warnings then, each once.
func TestAChosenCoverMakesBadCoverFilesWarnings(t *testing.T) {
	t.Parallel()
	own := jpg(t, 200, 200, 3)
	for name, content := range map[string]string{
		"not an image": "no", "not readable": jpg(t, 300, 300, 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := bare(t, map[string]string{"cover.jpg": content})
			if name == "not readable" {
				assert.NoError(t, os.Chmod(l.path("../rip/cover.jpg"), 0))
			}
			l.write("../own.jpg", own)
			out := newServer(t).run(l, chosen("../own.jpg", "--yes")...)
			assert.Equal(t, 1, strings.Count(out, "warning: "), "%s", out)
			assert.Contains(t, out, "cover.jpg")
			l.assertImages(caaItem, map[string]string{"cover.jpg": own})
		})
	}
}
