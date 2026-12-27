package picture

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func gradient(width, height int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.SetRGBA(x, y, color.RGBA{
				uint8(x * 7), uint8(y * 5), uint8(x + y), 255})
		}
	}
	return img
}

var (
	red   = color.RGBA{255, 0, 0, 255}
	green = color.RGBA{0, 255, 0, 255}
	blue  = color.RGBA{0, 0, 255, 255}
	white = color.RGBA{255, 255, 255, 255}
)

// quarters has a color in each corner: red, green, blue, and white, by rows.
func quarters(width, height int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	colors := []color.RGBA{red, green, blue, white}
	for y := range height {
		for x := range width {
			img.SetRGBA(x, y, colors[y*2/height*2+x*2/width])
		}
	}
	return img
}

func asJPEG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var out bytes.Buffer
	assert.NoError(t, jpeg.Encode(&out, img, nil))
	return out.Bytes()
}

func asPNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var out bytes.Buffer
	assert.NoError(t, png.Encode(&out, img))
	return out.Bytes()
}

// size checks for a baseline JPEG, and returns its size.
func size(t *testing.T, data []byte) [2]int {
	t.Helper()
	info, err := Inspect(data)
	assert.NoError(t, err)
	assert.Equal(t, JPEG, info.Format)
	assert.Equal(t, byte(0xc0), frame(data))
	return [2]int{info.Width, info.Height}
}

func TestSmallBaselineJPEGsAreKept(t *testing.T) {
	t.Parallel()
	for _, s := range [][2]int{{1, 1}, {1024, 1024}, {300, 1024}} {
		data := asJPEG(t, gradient(s[0], s[1]))
		made, err := Baseline(data, 1024, 0)
		assert.NoError(t, err)
		assert.True(t, bytes.Equal(data, made), "%v", s)
	}
}

func TestOthersBecomeBaselineJPEGsThatFit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		data []byte
		want [2]int
	}{
		{asPNG(t, gradient(500, 400)), [2]int{500, 400}},
		{asPNG(t, gradient(2048, 1025)), [2]int{1024, 513}},
		{asPNG(t, gradient(1025, 2050)), [2]int{512, 1024}},
		{asPNG(t, gradient(3000, 1)), [2]int{1024, 1}},
		{asJPEG(t, gradient(1025, 1025)), [2]int{1024, 1024}},
	} {
		made, err := Baseline(c.data, 1024, 0)
		assert.NoError(t, err)
		assert.Equal(t, c.want, size(t, made))
	}
}

func TestOneOfTooManyBytesIsEncodedAgain(t *testing.T) {
	t.Parallel()
	data := asJPEG(t, gradient(300, 200))
	// What follows the end of a JPEG is ignored.
	data = append(data, make([]byte, 5000)...)
	made, err := Baseline(data, 1024, len(data))
	assert.NoError(t, err)
	assert.True(t, bytes.Equal(data, made))
	made, err = Baseline(data, 1024, len(data)-1)
	assert.NoError(t, err)
	assert.False(t, bytes.Equal(data, made))
	assert.Equal(t, [2]int{300, 200}, size(t, made))
}

// oriented adds EXIF data with only an orientation.
func oriented(data []byte, orientation byte) []byte {
	out := []byte("\xff\xd8\xff\xe1\x00\x22Exif\x00\x00MM\x00\x2a\x00\x00" +
		"\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00")
	out = append(out, orientation, 0, 0, 0, 0, 0, 0)
	return append(out, data[2:]...)
}

// corners are the colors at the corners of an image, by rows.
func corners(t *testing.T, data []byte) [4]color.RGBA {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(data))
	assert.NoError(t, err)
	at := func(x, y int) color.RGBA {
		r, g, b, _ := img.At(x, y).RGBA()
		full := func(v uint32) uint8 {
			if v > 0x8000 {
				return 255
			}
			return 0
		}
		return color.RGBA{full(r), full(g), full(b), 255}
	}
	s := img.Bounds().Size()
	return [4]color.RGBA{
		at(0, 0), at(s.X-1, 0), at(0, s.Y-1), at(s.X-1, s.Y-1)}
}

func TestEncodedImagesAreUpright(t *testing.T) {
	t.Parallel()
	const r, g, b, w = 0, 1, 2, 3
	colors := []color.RGBA{red, green, blue, white}
	plain := asJPEG(t, quarters(1500, 900))
	for orientation, want := range map[byte][4]int{
		1: {r, g, b, w}, 2: {g, r, w, b}, 3: {w, b, g, r}, 4: {b, w, r, g},
		5: {r, b, g, w}, 6: {b, r, w, g}, 7: {w, g, b, r}, 8: {g, w, r, b},
	} {
		made, err := Baseline(oriented(plain, orientation), 1024, 0)
		assert.NoError(t, err)
		wanted := [2]int{1024, 614}
		if orientation > 4 {
			wanted = [2]int{614, 1024}
		}
		assert.Equal(t, wanted, size(t, made), "%d", orientation)
		assert.Equal(t, [4]color.RGBA{colors[want[0]], colors[want[1]],
			colors[want[2]], colors[want[3]]}, corners(t, made),
			"%d", orientation)
	}
	// One that is used as it is keeps its EXIF data.
	small := oriented(asJPEG(t, quarters(60, 30)), 6)
	made, err := Baseline(small, 1024, 0)
	assert.NoError(t, err)
	assert.True(t, bytes.Equal(small, made))
}

func TestDamagedEXIFDoesNotMatter(t *testing.T) {
	t.Parallel()
	plain := asJPEG(t, quarters(60, 30))
	bad := []byte("\xff\xd8\xff\xe1\x00\x10Exif\x00\x00MM\x00\x2a\xff\xff" +
		"\xff\xff")
	made, err := Baseline(append(bad, plain[2:]...), 20, 0)
	assert.NoError(t, err)
	assert.Equal(t, [2]int{20, 10}, size(t, made))
}

func TestEveryKindOfPNGBecomesRGB(t *testing.T) {
	t.Parallel()
	fill := func(img interface {
		image.Image
		Set(x, y int, c color.Color)
	}, c color.Color) image.Image {
		for y := range 8 {
			for x := range 8 {
				img.Set(x, y, c)
			}
		}
		return img
	}
	r := image.Rect(0, 0, 8, 8)
	for _, c := range []struct {
		img  image.Image
		want [3]int
	}{
		{fill(image.NewNRGBA(r), color.NRGBA{255, 255, 255, 0}), [3]int{}},
		{fill(image.NewNRGBA(r), color.NRGBA{200, 100, 0, 128}),
			[3]int{100, 50, 0}},
		{fill(image.NewGray(r), color.Gray{90}), [3]int{90, 90, 90}},
		{fill(image.NewRGBA64(r), color.RGBA{10, 200, 90, 255}),
			[3]int{10, 200, 90}},
	} {
		made, err := Baseline(asPNG(t, c.img), 1024, 0)
		assert.NoError(t, err)
		img, err := jpeg.Decode(bytes.NewReader(made))
		assert.NoError(t, err)
		red, green, blue, _ := img.At(4, 4).RGBA()
		for i, got := range []uint32{red, green, blue} {
			diff := int(got>>8) - c.want[i]
			assert.True(t, diff > -4 && diff < 4, "%v: %d", c.want, got>>8)
		}
	}
}

func TestDamageIsFound(t *testing.T) {
	t.Parallel()
	for name, data := range map[string][]byte{
		"JPEG": asJPEG(t, gradient(200, 200)),
		"PNG":  asPNG(t, gradient(200, 200)),
	} {
		cut := data[:len(data)/2]
		_, err := Inspect(cut)
		assert.NoError(t, err, "%s", name)
		_, err = Baseline(cut, 1024, 0)
		assert.Error(t, err, "%s", name)
		// A file that is only missing its last bytes.
		_, err = Baseline(data[:len(data)-2], 1024, 0)
		assert.Error(t, err, "%s", name)
	}
	for _, data := range []string{
		"", "cover", "GIF89a\x01\x00\x01\x00\x00\x00\x00", "\xff\xd8\xff",
		"\x89PNG\r\n\x1a\n",
	} {
		_, err := Baseline([]byte(data), 1024, 0)
		assert.Error(t, err, "%q", data)
	}
}

// claim changes the size that the header of a PNG states.
func claim(data []byte, side uint32) []byte {
	out := bytes.Clone(data)
	binary.BigEndian.PutUint32(out[16:], side)
	binary.BigEndian.PutUint32(out[20:], side)
	binary.BigEndian.PutUint32(out[29:], crc32.ChecksumIEEE(out[12:29]))
	return out
}

// Real ones are slow to make, so only the headers of these say that they are
// large.
func TestVeryLargeImagesAreDecodedUpToALimit(t *testing.T) {
	t.Parallel()
	small := asPNG(t, image.NewNRGBA(image.Rect(0, 0, 1, 1)))
	for _, side := range []uint32{17_000, 60_000} {
		_, err := Baseline(claim(small, side), 1024, 0)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "pixels are too many to decode")
	}
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	assert.NoError(t, err)
	return data
}

// junk adds a stray byte before the frame of a progressive JPEG, which the
// decoder skips.
func junk(data []byte) []byte {
	return bytes.Replace(data, []byte{0xff, 0xc2}, []byte{0, 0xff, 0xc2}, 1)
}

func TestDescribe(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		data []byte
		want string
	}{
		{asJPEG(t, gradient(6, 4)), "6x4 JPEG, "},
		{fixture(t, "progressive.jpg"), "24x24 progressive JPEG, "},
		{fixture(t, "cmyk.jpg"), "24x24 JPEG, "},
		{fixture(t, "progressive-cmyk.jpg"), "24x24 progressive JPEG, "},
		{asPNG(t, gradient(5, 7)), "5x7 PNG, "},
		{[]byte("\x1b[2J"), "unreadable image, 4 bytes"},
	} {
		assert.HasPrefix(t, Describe(c.data), c.want)
		assert.HasSuffix(t, Describe(c.data), " bytes")
	}
}

// rgb checks for a baseline JPEG in color or gray, and returns its middle.
func rgb(t *testing.T, data []byte) [3]uint32 {
	t.Helper()
	assert.Equal(t, [2]int{24, 24}, size(t, data))
	img, err := jpeg.Decode(bytes.NewReader(data))
	assert.NoError(t, err)
	_, ok := img.(*image.YCbCr)
	assert.True(t, ok, "%T", img)
	r, g, b, _ := img.At(12, 12).RGBA()
	return [3]uint32{r >> 8, g >> 8, b >> 8}
}

func TestProgressiveJPEGsBecomeBaseline(t *testing.T) {
	t.Parallel()
	for _, data := range [][]byte{
		fixture(t, "progressive.jpg"),
		junk(fixture(t, "progressive.jpg")),
	} {
		made, err := Baseline(data, 1024, 0)
		assert.NoError(t, err)
		rgb(t, made)
	}
	made, err := Baseline(fixture(t, "progressive-cmyk.jpg"), 1024, 0)
	assert.NoError(t, err)
	c := rgb(t, made)
	assert.True(t, c[0] > 150 && c[1] < 90 && c[2] < 90, "%v", c)
}

// A baseline one is embedded as it is, whatever its colors.
func TestABaselineCMYKJPEGIsKept(t *testing.T) {
	t.Parallel()
	data := fixture(t, "cmyk.jpg")
	made, err := Baseline(data, 1024, 0)
	assert.NoError(t, err)
	assert.True(t, bytes.Equal(data, made))
}

// sized changes the size that the frame of a JPEG states.
func sized(t *testing.T, data []byte, side uint16) []byte {
	t.Helper()
	out := bytes.Clone(data)
	at := bytes.Index(out, []byte{0xff, 0xc0})
	if at < 0 {
		at = bytes.Index(out, []byte{0xff, 0xc2})
	}
	assert.True(t, at >= 0)
	binary.BigEndian.PutUint16(out[at+5:], side)
	binary.BigEndian.PutUint16(out[at+7:], side)
	return out
}

func TestLargeJPEGsAreDecodedUpToALimit(t *testing.T) {
	t.Parallel()
	for name, data := range map[string][]byte{
		"baseline": sized(t, asJPEG(t, gradient(8, 8)), 16_000),
		"CMYK":     sized(t, fixture(t, "cmyk.jpg"), 13_000),
		"progressive with junk": junk(
			sized(t, fixture(t, "progressive.jpg"), 9_000)),
		"progressive CMYK": sized(t,
			fixture(t, "progressive-cmyk.jpg"), 8_000),
	} {
		_, err := Baseline(data, 1024, 0)
		assert.Error(t, err, "%s", name)
		assert.Contains(t, err.Error(), "pixels are too many", "%s", name)
	}
}

func TestWhatDecodingTakes(t *testing.T) {
	t.Parallel()
	// An interlaced PNG is put together from passes of up to half its size.
	interlaced := asPNG(t, image.NewNRGBA(image.Rect(0, 0, 8, 8)))
	interlaced[28] = 1
	binary.BigEndian.PutUint32(interlaced[29:],
		crc32.ChecksumIEEE(interlaced[12:29]))
	for _, c := range []struct {
		data  []byte
		pixel uint64
	}{
		{asJPEG(t, gradient(8, 8)), 4},
		{asPNG(t, gradient(8, 8)), 4},
		{fixture(t, "cmyk.jpg"), 8},
		{fixture(t, "progressive.jpg"), 16},
		{junk(fixture(t, "progressive.jpg")), 16},
		{fixture(t, "progressive-cmyk.jpg"), 20},
		{interlaced, 6},
	} {
		info, err := Inspect(c.data)
		assert.NoError(t, err)
		pixels := uint64(info.Width * info.Height)
		// The result is also held, and a turned copy of it.
		assert.Equal(t, pixels*(c.pixel+8), memory(info, 1024))
		// Scaling holds the original, and a row of the result for each of
		// its rows.
		assert.Equal(t, pixels*c.pixel+
			4*uint64(info.Height)*scalePixel+4*4*8, memory(info, 4))
	}
}

// Scaling takes memory for every row of the original, which a very narrow one
// has many of.
func TestAVeryNarrowImageIsNotScaled(t *testing.T) {
	t.Parallel()
	data := asPNG(t, image.NewNRGBA(image.Rect(0, 0, 1, 1)))
	binary.BigEndian.PutUint32(data[20:], 200_000_000)
	binary.BigEndian.PutUint32(data[29:], crc32.ChecksumIEEE(data[12:29]))
	_, err := Baseline(data, 1024, 0)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "pixels are too many to decode")
}

func TestThumbnailsAreSmallUprightPNGs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		data []byte
		want [2]int
	}{
		{asJPEG(t, gradient(1200, 600)), [2]int{480, 240}},
		{asPNG(t, gradient(30, 20)), [2]int{30, 20}},
		// Orientation 6 is on its side.
		{oriented(asJPEG(t, gradient(40, 20)), 6), [2]int{20, 40}},
	} {
		small, width, height, err := Thumbnail(c.data, 480)
		assert.NoError(t, err)
		info, err := Inspect(small)
		assert.NoError(t, err)
		assert.Equal(t, PNG, info.Format)
		assert.Equal(t, c.want, [2]int{width, height})
		assert.Equal(t, c.want, [2]int{info.Width, info.Height})
	}
	_, _, _, err := Thumbnail([]byte("\x1b[31m"), 480)
	assert.Error(t, err)
}
