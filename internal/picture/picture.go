// Package picture reads and scales JPEG and PNG images, such as covers, for
// any kind of media. What it is given is untrusted.
package picture

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"iter"
	"runtime"
	"sync"

	"github.com/kovidgoyal/imaging/exif"
	"golang.org/x/image/draw"
	"golang.org/x/image/math/f64"
)

// Version names how Baseline encodes. It has to change whenever that gives
// other bytes, since results are cached. A new Go can change the JPEG encoder.
var Version = "1 " + runtime.Version()

const (
	quality = 90
	// maxDecoded is the most memory that decoding and scaling an image may
	// take, which is enough for 12000x12000 pixels with transparency.
	maxDecoded = 1 << 30
	// largeDecode is where only one is decoded at a time.
	largeDecode = 1 << 27
	// scalePixel is what scaling keeps for each pixel between its two passes.
	scalePixel = 32
)

// Format is an image format, as the image package names it.
type Format string

// The formats that are read.
const (
	JPEG Format = "jpeg"
	PNG  Format = "png"
)

// large is held while an image that takes much memory is decoded.
var large sync.Mutex

// Info is what an image's header says.
type Info struct {
	Format        Format
	Width, Height int
	// Progressive JPEGs can't be shown by some players.
	Progressive bool

	// pixel is how many bytes decoding takes for each pixel.
	pixel uint64
}

// Inspect reads an image's header.
func Inspect(data []byte) (Info, error) {
	config, name, err := image.DecodeConfig(bytes.NewReader(data))
	info := Info{Format: Format(name), Width: config.Width,
		Height: config.Height, pixel: 4}
	switch {
	case errors.Is(err, image.ErrFormat),
		err == nil && info.Format != JPEG && info.Format != PNG:
		return Info{}, errors.New("not a JPEG or PNG image")
	case err != nil:
		return Info{}, err
	case info.Width <= 0 || info.Height <= 0:
		return Info{}, errors.New("the image is empty")
	}
	if info.Format == PNG {
		switch config.ColorModel {
		case color.RGBA64Model, color.NRGBA64Model, color.Gray16Model:
			info.pixel = 8
		}
		// An interlaced one is put together from passes, of which the
		// last has half the pixels.
		if len(data) > 28 && data[28] == 1 {
			info.pixel += info.pixel / 2
		}
		return info, nil
	}
	// CMYK and RGB are decoded into planes and then converted.
	converted := config.ColorModel != color.YCbCrModel &&
		config.ColorModel != color.GrayModel
	if converted {
		info.pixel = 8
	}
	// A marker that isn't found could be that of a progressive one, for
	// which the decoder also keeps every coefficient.
	switch frame(data) {
	case 0, 0xc2, 0xc6, 0xca, 0xce:
		info.Progressive, info.pixel = true, 16
		if converted {
			info.pixel = 20
		}
	}
	return info, nil
}

// Extension is that of a file in this format.
func (i Info) Extension() string {
	if i.Format == PNG {
		return ".png"
	}
	return ".jpg"
}

// ShorterSide is the side to rank covers by, so that a wide scan doesn't beat
// a square front.
func (i Info) ShorterSide() int { return min(i.Width, i.Height) }

// Describe says what an image is, for a review.
func Describe(data []byte) string {
	info, err := Inspect(data)
	if err != nil {
		return fmt.Sprintf("unreadable image, %d bytes", len(data))
	}
	format := "JPEG"
	switch {
	case info.Format == PNG:
		format = "PNG"
	case info.Progressive:
		format = "progressive JPEG"
	}
	return fmt.Sprintf("%dx%d %s, %d bytes",
		info.Width, info.Height, format, len(data))
}

// Baseline returns a baseline JPEG of an image with no side over most. One
// that already is that, and isn't over maxBytes unless that is 0, is returned
// as it is. Anything else is encoded again, upright, and on black where it is
// transparent. An image is never scaled up.
func Baseline(data []byte, most, maxBytes int) ([]byte, error) {
	// Decoded even if it is used as it is, to find damage.
	info, img, done, err := decode(data, most)
	if err != nil {
		return nil, err
	}
	defer done()
	if info.Format == JPEG && frame(data) == 0xc0 &&
		max(info.Width, info.Height) <= most &&
		(maxBytes == 0 || len(data) <= maxBytes) {
		return data, nil
	}
	var out bytes.Buffer
	upright := turn(fit(img, most), orientation(data))
	err = jpeg.Encode(&out, upright, &jpeg.Options{Quality: quality})
	if err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// Thumbnail returns an upright PNG of an image with no side over most, and its
// width and height.
func Thumbnail(data []byte, most int) ([]byte, int, int, error) {
	_, img, done, err := decode(data, most)
	if err != nil {
		return nil, 0, 0, err
	}
	defer done()
	var out bytes.Buffer
	upright := turn(fit(img, most), orientation(data))
	if err := png.Encode(&out, upright); err != nil {
		return nil, 0, 0, err
	}
	size := upright.Bounds()
	return out.Bytes(), size.Dx(), size.Dy(), nil
}

// decode reads an image that is to be scaled to most, within the memory limit.
// done has to be called once it isn't needed.
func decode(data []byte, most int) (Info, image.Image, func(), error) {
	info, err := Inspect(data)
	if err != nil {
		return info, nil, nil, err
	}
	need := memory(info, most)
	if need > maxDecoded {
		return info, nil, nil, fmt.Errorf("%dx%d pixels are too many to decode",
			info.Width, info.Height)
	}
	done := func() {}
	if need > largeDecode {
		large.Lock()
		done = large.Unlock
	}
	var img image.Image
	if info.Format == PNG {
		img, err = png.Decode(bytes.NewReader(data))
	} else {
		img, err = jpeg.Decode(bytes.NewReader(data))
	}
	if err != nil {
		done()
		return info, nil, nil, err
	}
	return info, img, done, nil
}

// memory is how much decoding and scaling an image holds at once, or more than
// the limit for one that is far over it.
func memory(info Info, most int) uint64 {
	pixels := uint64(info.Width) * uint64(info.Height)
	// Also keeps the sums below from overflowing.
	if pixels > maxDecoded {
		return pixels
	}
	w, h := fitted(info.Width, info.Height, most)
	// The result, and a turned copy of it.
	need := pixels*info.pixel + 8*uint64(w)*uint64(h)
	// Scaling keeps a row of the result for each row of the original.
	if w != info.Width || h != info.Height {
		need += uint64(w) * uint64(info.Height) * scalePixel
	}
	return need
}

// fitted is a size with no side over most, rounded to the nearest pixel.
func fitted(w, h, most int) (int, int) {
	long := max(w, h)
	if long <= most {
		return w, h
	}
	scaled := func(side int) int {
		return max(1, (side*most+long/2)/long)
	}
	return scaled(w), scaled(h)
}

// fit draws an image on black, with no side over most.
func fit(img image.Image, most int) *image.RGBA {
	b := img.Bounds()
	w, h := fitted(b.Dx(), b.Dy(), most)
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(out, out.Bounds(), image.Black, image.Point{}, draw.Src)
	if w == b.Dx() && h == b.Dy() {
		draw.Draw(out, out.Bounds(), img, b.Min, draw.Over)
	} else {
		draw.CatmullRom.Scale(out, out.Bounds(), img, b, draw.Over, nil)
	}
	return out
}

// turn makes an image upright, as its EXIF orientation says.
func turn(img *image.RGBA, orientation int) *image.RGBA {
	if orientation < 2 || orientation > 8 {
		return img
	}
	b := img.Bounds()
	w, h := float64(b.Dx()), float64(b.Dy())
	// Where each pixel goes, for the orientations 2 to 8.
	to := [...]f64.Aff3{
		{-1, 0, w, 0, 1, 0},
		{-1, 0, w, 0, -1, h},
		{1, 0, 0, 0, -1, h},
		{0, 1, 0, 1, 0, 0},
		{0, -1, h, 1, 0, 0},
		{0, -1, h, -1, 0, w},
		{0, 1, 0, -1, 0, w},
	}[orientation-2]
	size := image.Rect(0, 0, b.Dx(), b.Dy())
	if orientation > 4 {
		size = image.Rect(0, 0, b.Dy(), b.Dx())
	}
	out := image.NewRGBA(size)
	draw.NearestNeighbor.Transform(out, to, img, b, draw.Src, nil)
	return out
}

// orientation reads a JPEG's EXIF orientation, or 1. Damaged EXIF data
// doesn't matter.
func orientation(data []byte) int {
	for marker, content := range segments(data) {
		if marker != 0xe1 || !bytes.HasPrefix(content, []byte("Exif\x00")) {
			continue
		}
		found, err := exif.Decode(content)
		if err != nil {
			break
		}
		tag, err := found.Get(exif.Orientation)
		if err != nil {
			break
		}
		if n, err := tag.Int(0); err == nil {
			return n
		}
		break
	}
	return 1
}

// frame is the marker that says how a JPEG is encoded, or 0. 0xc0 is baseline.
func frame(data []byte) byte {
	for marker := range segments(data) {
		// 0xc4, 0xc8, and 0xcc are tables among the frame markers.
		if marker >= 0xc0 && marker <= 0xcf &&
			marker != 0xc4 && marker != 0xc8 && marker != 0xcc {
			return marker
		}
	}
	return 0
}

// segments are a JPEG's markers and their contents, up to the first scan.
func segments(data []byte) iter.Seq2[byte, []byte] {
	return func(yield func(byte, []byte) bool) {
		if !bytes.HasPrefix(data, []byte{0xff, 0xd8}) {
			return
		}
		for at := 2; at+4 <= len(data) && data[at] == 0xff; {
			marker := data[at+1]
			switch {
			case marker == 0xff: // padding
				at++
				continue
			case marker == 0x01 || marker >= 0xd0 && marker <= 0xd8:
				at += 2
				continue
			// The decoder takes ff 00 for junk, not for a segment.
			case marker == 0x00 || marker == 0xda || marker == 0xd9:
				return
			}
			end := at + 2 + int(binary.BigEndian.Uint16(data[at+2:]))
			if end < at+4 || end > len(data) || !yield(marker, data[at+4:end]) {
				return
			}
			at = end
		}
	}
}
