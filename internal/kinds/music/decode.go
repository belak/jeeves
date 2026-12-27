package music

// Hashing a FLAC whose header has no MD5, as FLAC would have.

import (
	"bufio"
	"crypto/md5"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/belak/jeeves/internal/core"
)

// hashSamples decodes a FLAC with flac, and returns the MD5 of its samples.
func hashSamples(path string, head header) (core.ContentHash, error) {
	hash, _, err := decodeFLAC(path, head)
	return hash, err
}

// decodeFLAC decodes a FLAC, and returns the MD5 of its samples and how many
// there are in each channel.
func decodeFLAC(path string, head header) (core.ContentHash, uint64, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	// flac fails on an ID3v1 tag, so it only gets what is between the tags.
	stream := io.NewSectionReader(file, head.id3v2, head.end-head.id3v2)

	sum := md5.New()
	var size counter
	err = runProgram(stream, func(wav io.Reader) error {
		return readSamples(bufio.NewReader(wav), head,
			io.MultiWriter(sum, &size))
	}, "flac", "--decode", "--stdout", "--silent", "-")
	if err != nil {
		return "", 0, err
	}
	frame := (head.depth + 7) / 8 * head.channels
	return core.ContentHash(fmt.Sprintf("flac-md5:%x", sum.Sum(nil))),
		uint64(size) / uint64(frame), nil
}

// counter counts the bytes written to it.
type counter uint64

func (c *counter) Write(p []byte) (int, error) {
	*c += counter(len(p))
	return len(p), nil
}

// readSamples writes the samples of a WAV from flac to out, as FLAC's MD5
// takes them: signed, little-endian, and in the fewest whole bytes.
func readSamples(wav io.Reader, head header, out io.Writer) error {
	bad := errors.New("what flac decoded can't be read")
	var start [12]byte
	if _, err := io.ReadFull(wav, start[:]); err != nil ||
		string(start[8:]) != "WAVE" {
		return bad
	}
	container := 0
	for {
		var chunk [8]byte
		if _, err := io.ReadFull(wav, chunk[:]); err != nil {
			return bad
		}
		size := int64(binary.LittleEndian.Uint32(chunk[4:]))
		// Its size isn't used, since flac can't always state it.
		if string(chunk[:4]) == "data" {
			break
		}
		content := make([]byte, min(size+size%2, 1<<10))
		if _, err := io.ReadFull(wav, content); err != nil {
			return bad
		}
		if string(chunk[:4]) == "fmt " && len(content) >= 16 {
			block := int(binary.LittleEndian.Uint16(content[12:]))
			container = block / head.channels
		}
	}
	width := (head.depth + 7) / 8
	// Samples are at the top of their bytes.
	shift := 32 - head.depth
	if container != width || width < 1 || width > 4 {
		return bad
	}

	frame := width * head.channels
	// Anything after the samples is a byte of padding.
	left := int64(head.samples) * int64(frame)
	if head.samples > 0 {
		wav = io.LimitReader(wav, left)
	}
	block := make([]byte, 4096*frame)
	for {
		n, err := io.ReadFull(wav, block)
		if n%frame != 0 {
			return bad
		}
		left -= int64(n)
		samples := block[:n]
		for i := 0; i < n; i += width {
			var value uint32
			for j := range width {
				value |= uint32(samples[i+j]) << (32 - 8*width + 8*j)
			}
			// WAV's 8 bits are unsigned.
			if width == 1 {
				value ^= 1 << 31
			}
			sample := int32(value) >> shift
			for j := range width {
				samples[i+j] = byte(sample >> (8 * j))
			}
		}
		if _, err := out.Write(samples); err != nil {
			return err
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			return err
		}
	}
	if head.samples > 0 && left != 0 {
		return errors.New("flac decoded less audio than the file says it has")
	}
	return nil
}
