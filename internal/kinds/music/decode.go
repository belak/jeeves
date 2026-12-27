package music

// Hashing a FLAC whose header has no MD5, as FLAC would have.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
)

// decodeFLAC decodes a FLAC and encodes it again, and returns the header of
// the result, which states the MD5 and the number of the samples.
func decodeFLAC(path string, head header) (header, error) {
	file, err := os.Open(path)
	if err != nil {
		return header{}, err
	}
	defer file.Close()
	// To a pipe, flac couldn't go back and fill in the MD5.
	out, err := os.CreateTemp("", "jeeves-*.flac")
	if err != nil {
		return header{}, err
	}
	defer out.Close()
	// Without a name, it can't be left behind. flac gets it as its fd 3.
	if err := os.Remove(out.Name()); err != nil {
		return header{}, err
	}

	// flac fails on ID3 tags, so it only gets what is between them.
	stream := flacStream(file, head)
	args := []string{
		"-0", "--lax", "--silent", "--force", "--output-name=/dev/fd/3",
	}
	// Without a length, the WAV that flac writes can't state its own.
	if head.samples == 0 {
		args = append(args, "--ignore-chunk-sizes")
	}
	var encodeErr error
	err = runProgram(stream, func(wav io.Reader) error {
		encode := exec.Command("flac", append(args, "-")...)
		encode.Stdin = wav
		encode.ExtraFiles = []*os.File{out}
		encodeErr = run(encode, nil)
		return encodeErr
	}, "flac", "--decode", "--stdout", "--silent", "-")
	var exit *exec.ExitError
	if encodeErr == nil && errors.As(err, &exit) && exit.Exited() {
		err = fmt.Errorf("the audio is damaged: %w", err)
	}
	if err != nil {
		return header{}, err
	}
	again, err := readHeader(fmt.Sprintf("/dev/fd/%d", out.Fd()))
	if err != nil {
		return header{}, fmt.Errorf("what flac decoded can't be read: %w", err)
	}
	if head.samples > 0 && again.samples != head.samples {
		return header{}, errors.New(
			"flac decoded less audio than the file says it has")
	}
	return again, nil
}
