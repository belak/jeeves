//go:build testhooks

package e2e

// Drawing covers in the review, choosing one with import --cover, and listing
// those that weren't chosen.

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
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
