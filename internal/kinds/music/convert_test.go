package music

import (
	"crypto/md5"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

// waveMD5 is what a FLAC of a WAV that wave made has to say about its audio:
// the hash of its samples, signed and at the bottom of their bytes.
func waveMD5(wav []byte, depth int) string {
	width := (depth + 7) / 8
	var out []byte
	for data := wav[68:]; len(data) >= width; data = data[width:] {
		var b [4]byte
		copy(b[4-width:], data[:width])
		if width == 1 {
			b[3] ^= 0x80 // unsigned in a WAV
		}
		value := int32(binary.LittleEndian.Uint32(b[:])) >> (32 - depth)
		out = append(out,
			binary.LittleEndian.AppendUint32(nil, uint32(value))[:width]...)
	}
	return fmt.Sprintf("%x", md5.Sum(out))
}

func program(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	assert.NoError(t, err, "%s", out)
	return string(out)
}

// Every depth with every number of channels arrives exactly, from each format.
func TestArchivingKeepsEveryShapeExactly(t *testing.T) {
	t.Parallel()
	const samples = 10_000
	rates := []int{44_100, 96_000, 192_000}
	for i, depth := range []int{8, 12, 16, 20, 24, 32} {
		for j, channels := range []int{1, 2, 6} {
			rate := rates[(i+j)%len(rates)]
			for _, ext := range []string{".wav", ".aiff", ".flac"} {
				// flac can't tell which speakers more than two are for.
				if ext == ".aiff" && channels > 2 {
					continue
				}
				name := fmt.Sprintf("%d bits, %d, %d Hz%s",
					depth, channels, rate, ext)
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					folder := t.TempDir()
					wav := wave(rate, depth, channels, samples)
					source := filepath.Join(folder, "source.wav")
					assert.NoError(t, os.WriteFile(source, wav, 0o600))
					from := source
					if ext != ".wav" {
						from = filepath.Join(folder, "in.flac")
						program(t, "flac", "--silent", "--lax", "-0",
							"-o", from, source)
					}
					if ext == ".aiff" {
						flac := from
						from = filepath.Join(folder, "in.aiff")
						program(t, "flac", "--silent", "-d",
							"--force-aiff-format", "-o", from, flac)
					}

					to := filepath.Join(folder, "out.flac")
					format, err := Kind{}.ArchiveFormat(from)
					assert.NoError(t, err)
					err = format.Produce(from, to,
						func(path string) error {
							return Kind{}.Write(path,
								core.Fields{"title": core.Text("T")},
								nil, nil)
						})
					assert.NoError(t, err)
					assert.Equal(t, fmt.Sprintf("%d\n%d\n%d\n%d\n%s\nTITLE=T\n",
						rate, depth, channels, samples, waveMD5(wav, depth)),
						program(t, "metaflac", "--show-sample-rate",
							"--show-bps", "--show-channels",
							"--show-total-samples", "--show-md5sum",
							"--show-tag=TITLE", to))
					program(t, "flac", "--test", "--silent", to)
				})
			}
		}
	}
}
