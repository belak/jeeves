//go:build testhooks

package e2e

// Choosing covers and embedding them in the files of a library.

import (
	"bytes"
	"crypto/md5"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"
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
