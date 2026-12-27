package music

// MP3s, which lame encodes from what flac decodes.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"

	"go.senan.xyz/taglib"
)

// The sample rates that lame takes. With others, it makes files of the wrong
// length without failing.
const minRate, maxRate = 8000, 192_000

// The bitrates that LAME's -V levels average, in bits a second.
var bitrates = []uint64{245_000, 225_000, 190_000, 175_000, 165_000,
	130_000, 115_000, 100_000, 85_000, 65_000}

// Check refuses a FLAC that can't become an MP3, and returns about how large
// the MP3 gets, counting the pictures of the FLAC as they are.
func (t target) Check(path string) (int64, error) {
	head, err := readHeader(path)
	if err != nil {
		return 0, err
	}
	switch {
	case head.channels > 2:
		return 0, fmt.Errorf("has %d channels, but an MP3 can only have 2",
			head.channels)
	case head.rate < minRate || head.rate > maxRate:
		return 0, fmt.Errorf("has a sample rate of %d Hz, but lame can only "+
			"convert %d to %d Hz", head.rate, minRate, maxRate)
	}
	quality, err := strconv.Atoi(t.quality)
	if err != nil {
		return 0, err
	}
	size := int64(head.samples * bitrates[quality] / 8 / uint64(head.rate))
	for _, p := range head.pictures {
		size += int64(len(p.data))
	}
	return size, nil
}

// Convert makes an MP3 of a FLAC, and decodes it to check its length.
func (t target) Convert(from, to string) error {
	head, err := readHeader(from)
	if err != nil {
		return err
	}
	if head.samples == 0 {
		decoded, err := decodeFLAC(from, head)
		if err != nil {
			return err
		}
		head.samples = decoded.samples
	}
	if err := t.encodeMP3(from, to, head); err != nil {
		return err
	}
	return checkLength(to, head)
}

// encodeMP3 pipes what flac decodes into lame.
func (t target) encodeMP3(from, to string, head header) error {
	file, err := os.Open(from)
	if err != nil {
		return err
	}
	defer file.Close()
	mode := "j"
	if head.channels == 1 {
		mode = "m"
	}
	lame := exec.Command("lame", "--silent", "--noreplaygain",
		"-V", t.quality, "-m", mode, "-", to)
	// Options from the environment would change what it makes.
	lame.Env = append(os.Environ(), "LAMEOPT=")
	// flac fails on ID3 tags, so it only gets what is between them. lame
	// doesn't fail when what it gets is cut, so flac's failing counts first.
	return runProgram(flacStream(file, head), func(wav io.Reader) error {
		lame.Stdin = wav
		return run(lame, nil)
	}, "flac", "--decode", "--stdout", "--silent", "-")
}

// checkLength decodes an MP3, and compares its length with that of the audio
// that it was made from.
func checkLength(path string, from header) error {
	made, err := taglib.ReadProperties(path)
	if err != nil {
		return fmt.Errorf("what lame made can't be read: %w", err)
	}
	rate, channels := uint64(made.SampleRate), uint64(made.Channels)
	if channels != uint64(from.channels) || rate == 0 {
		return errors.New("lame changed the number of channels")
	}
	var bytes int64
	err = runProgram(nil, func(samples io.Reader) error {
		bytes, err = io.Copy(io.Discard, samples)
		return err
	}, "lame", "--decode", "-t", "--silent", path, "-")
	if err != nil {
		return err
	}
	got := uint64(bytes) / (2 * channels)
	// Another rate can round the length.
	want := from.samples * rate / uint64(from.rate)
	if slack := max(rate/1000, 2); got+slack < want || got > want+slack {
		return fmt.Errorf("what lame made can't be used: it has %d samples "+
			"instead of %d", got, want)
	}
	return nil
}
