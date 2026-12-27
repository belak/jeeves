package music

import (
	"encoding/binary"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// wave is a WAV of random samples, which are at the top of their bytes.
func wave(rate, depth, channels, samples int) []byte {
	le := binary.LittleEndian
	width := (depth + 7) / 8
	data := samples * channels * width

	out := []byte("RIFF")
	out = le.AppendUint32(out, uint32(60+data+data%2))
	out = append(out, "WAVEfmt "...)
	out = le.AppendUint32(out, 40)
	out = le.AppendUint16(out, 0xfffe) // the extensible format
	out = le.AppendUint16(out, uint16(channels))
	out = le.AppendUint32(out, uint32(rate))
	out = le.AppendUint32(out, uint32(rate*channels*width))
	out = le.AppendUint16(out, uint16(channels*width))
	out = le.AppendUint16(out, uint16(8*width))
	out = le.AppendUint16(out, 22)
	out = le.AppendUint16(out, uint16(depth))
	out = le.AppendUint32(out, 0) // no speakers
	out = append(out, "\x01\x00\x00\x00\x00\x00\x10\x00"+
		"\x80\x00\x00\xaa\x00\x38\x9b\x71data"...)
	out = le.AppendUint32(out, uint32(data))

	random := rand.New(rand.NewPCG(1, 2))
	for range samples * channels {
		value := random.Uint32() >> (32 - depth) << (8*width - depth)
		out = append(out, le.AppendUint32(nil, value)[:width]...)
	}
	return append(out, make([]byte, data%2)...)
}

func TestHashesWithoutAnMD5(t *testing.T) {
	t.Parallel()
	for _, depth := range []int{8, 12, 16, 20, 24, 32} {
		for _, channels := range []int{1, 2, 6} {
			name := strconv.Itoa(depth) + " bits, " + strconv.Itoa(channels)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				folder := t.TempDir()
				in := filepath.Join(folder, "in.wav")
				// An odd size gets a byte of padding.
				assert.NoError(t, os.WriteFile(
					in, wave(44_100, depth, channels, 10_001), 0o600))
				path := filepath.Join(folder, "a.flac")
				flac := exec.Command("flac", "--silent", "-o", path, in)
				out, err := flac.CombinedOutput()
				assert.NoError(t, err, "%s", out)
				md5, err := exec.Command(
					"metaflac", "--show-md5sum", path).Output()
				assert.NoError(t, err)
				want := "flac-md5:" + strings.TrimSpace(string(md5))

				content, err := os.ReadFile(path)
				assert.NoError(t, err)
				copy(content[4+4+18:], make([]byte, 16))
				assert.NoError(t, os.WriteFile(path, content, 0o600))
				got, err := hashFLAC(path)
				assert.NoError(t, err)
				assert.Equal(t, want, string(got))

				// Without its length too.
				content[4+4+13] &= 0xf0
				copy(content[4+4+14:], make([]byte, 4))
				assert.NoError(t, os.WriteFile(path, content, 0o600))
				got, err = hashFLAC(path)
				assert.NoError(t, err)
				assert.Equal(t, want, string(got))

				assert.NoError(t,
					os.WriteFile(path, content[:len(content)*2/3], 0o600))
				cut, err := hashFLAC(path)
				assert.True(t, err != nil || string(cut) != want)
			})
		}
	}
}
