package music

// Making what import is given into FLACs: compressing FLACs again, and
// converting WAV and AIFF files.

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.senan.xyz/taglib"

	"github.com/belak/jeeves/internal/core"
)

// pcmType is the usual extension of a WAV or AIFF with this name, or "".
func pcmType(name string) string {
	switch extension(name) {
	case ".wav", ".wave", ".bwf":
		return ".wav"
	case ".aif", ".aiff", ".aifc":
		return ".aiff"
	}
	return ""
}

// readPCM reads the tags of a WAV or AIFF through TagLib.
func readPCM(path string) (core.FileData, error) {
	properties, err := taglib.ReadProperties(path)
	if err != nil {
		return core.FileData{}, fmt.Errorf("reading its length: %w", err)
	}
	tags, err := taglib.ReadTags(path)
	if err != nil {
		return core.FileData{}, fmt.Errorf("reading tags: %w", err)
	}
	fields, extra := split(tags, schema)
	data := core.FileData{Fields: fields, Extra: extra,
		Length: properties.Length, HashType: core.HashSlow}
	pictures, err := readPictures(path)
	if err != nil {
		return core.FileData{}, err
	}
	addPictures(&data, pictures)
	return data, nil
}

func hashPCM(path string) (core.ContentHash, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", err
	}
	return core.ContentHash(fmt.Sprintf("sha256:%x", sum.Sum(nil))), nil
}

// verifyPCM refuses what can't be converted, by converting it quickly and
// throwing the result away.
func verifyPCM(path string) (core.Verified, error) {
	properties, err := taglib.ReadProperties(path)
	if err != nil {
		return core.Verified{}, fmt.Errorf("reading its length: %w", err)
	}
	if properties.Channels == 0 {
		return core.Verified{},
			errors.New("not a complete WAV or AIFF file")
	}
	folder, err := os.MkdirTemp("", "jeeves-flac-*")
	if err != nil {
		return core.Verified{}, err
	}
	defer func() { _ = os.RemoveAll(folder) }()
	err = convertPCM(path, filepath.Join(folder, "test.flac"), "-0")
	if err != nil {
		return core.Verified{}, err
	}
	return core.Verified{Length: properties.Length}, nil
}

// ArchiveFormat says that FLACs are compressed, and that WAV and AIFF files
// become FLACs.
func (Kind) ArchiveFormat(path string) (core.ArchiveFormat, error) {
	switch {
	case extension(path) == ".flac":
		return core.ArchiveFormat{
			Extension: ".flac", Review: "recompressed", Progress: "compressing",
			Produce: func(from, to string, write func(string) error) error {
				// Remove tags the encoder can't handle before recompressing.
				if err := write(from); err != nil {
					return err
				}
				return compress(from, to)
			},
		}, nil
	case pcmType(path) != "":
		return core.ArchiveFormat{
			Extension: ".flac", Review: "converted to FLAC", Progress: "converting",
			Produce: func(from, to string, write func(string) error) error {
				if err := convertPCM(from, to, "-8"); err != nil {
					return err
				}
				if err := carryPictures(from, to); err != nil {
					return err
				}
				return write(to)
			},
		}, nil
	}
	return core.ArchiveFormat{}, nil
}

// carryPictures adds the pictures of a WAV or AIFF to the FLAC made from it.
// The import checked that one it needs isn't too large.
func carryPictures(from, to string) error {
	pictures, err := readPictures(from)
	if err != nil {
		return err
	}
	n := 0
	for _, p := range pictures {
		if len(p.data)+len(p.desc.Description) > maxPicture {
			continue
		}
		err := taglib.WriteImageOptions(to, p.data, n,
			p.desc.Type, p.desc.Description, p.desc.MIMEType)
		if err != nil {
			return fmt.Errorf("writing a picture: %w", err)
		}
		n++
	}
	return nil
}

// encode runs the encoder. --lax allows the sample rates outside the FLAC
// Subset, and changes nothing else at this level.
func encode(from, to string, args ...string) error {
	args = append([]string{"-8", "--lax", "--silent"}, args...)
	return runProgram(nil, nil, "flac",
		append(args, "-o", to, "--", from)...)
}

// tagsAndPictures is what has to survive compressing.
func tagsAndPictures(path string) (map[string][]string, []taglib.ImageDesc, error) {
	tags, err := taglib.ReadTags(path)
	if err != nil {
		return nil, nil, fmt.Errorf("reading tags: %w", err)
	}
	properties, err := taglib.ReadProperties(path)
	if err != nil {
		return nil, nil, fmt.Errorf("reading its pictures: %w", err)
	}
	return tags, properties.Images, nil
}

// compress encodes a FLAC again. One without an MD5 gets one.
func compress(from, to string) error {
	head, err := readHeader(from)
	if err != nil {
		return err
	}
	// What the result has to hold, which the header might not say.
	want := head
	if head.md5 == [16]byte{} || head.samples == 0 {
		decoded, err := decodeFLAC(from, head)
		if err != nil {
			return err
		}
		want.md5, want.samples = decoded.md5, decoded.samples
		if head.md5 != [16]byte{} && head.md5 != decoded.md5 {
			return errors.New("the audio is damaged")
		}
	}
	// flac refuses to encode one that doesn't say how long it is.
	if head.samples == 0 {
		err := runProgram(nil, nil, "metaflac",
			fmt.Sprintf("--set-total-samples=%d", want.samples), "--", from)
		if err != nil {
			return err
		}
	}
	if err := encode(from, to); err != nil {
		return err
	}

	made, err := readHeader(to)
	if err != nil {
		return fmt.Errorf("what flac made can't be read: %w", err)
	}
	switch {
	case made.rate != want.rate || made.channels != want.channels ||
		made.bits != want.bits:
		return errors.New("flac changed the format of the audio")
	case made.samples != want.samples:
		return errors.New("flac changed the length of the audio")
	case made.md5 != want.md5:
		return errors.New("flac changed the audio")
	}
	if err := testFLAC(to, made); err != nil {
		return err
	}
	tags, pictures, err := tagsAndPictures(from)
	if err != nil {
		return err
	}
	newTags, newPictures, err := tagsAndPictures(to)
	if err != nil {
		return err
	}
	if !maps.EqualFunc(tags, newTags, slices.Equal) ||
		!slices.Equal(pictures, newPictures) {
		return errors.New("flac changed the tags or pictures")
	}
	return nil
}

// lengthSlack is what TagLib's length in milliseconds can be off by.
const lengthSlack = time.Millisecond

// legacyWarning is about a plain WAV with more than 16 bits, which many
// programs write. It is whole.
const legacyWarning = "legacy WAVE file has format type 1"

// encodePCM runs the encoder on a WAV or AIFF. A file that is cut is only a
// warning to flac, so any other warning refuses it. Chunks that it doesn't
// know are only no warning if it keeps them.
func encodePCM(from, to, level string) error {
	cmd := exec.Command("flac", level, "--lax", "--silent",
		"--keep-foreign-metadata", "-o", to, "--", from)
	// The warnings are told apart by their words.
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := run(cmd, nil)
	if err == nil {
		for line := range strings.Lines(stderr.String()) {
			if strings.Contains(line, "WARNING") &&
				!strings.Contains(line, legacyWarning) {
				err = errors.New(strings.TrimSpace(line))
				break
			}
		}
	}
	if err == nil {
		return nil
	}
	// The caller names the input, and from can be a copy of it.
	plain := strings.NewReplacer(from, "it", filepath.Base(from)+": ", "")
	return fmt.Errorf("flac can't convert it: %s", plain.Replace(err.Error()))
}

// convertPCM encodes a WAV or AIFF, and removes the chunks that were kept.
func convertPCM(from, to, level string) error {
	if err := encodePCM(from, to, level); err != nil {
		return err
	}
	err := runProgram(nil, nil, "metaflac", "--remove",
		"--block-type=APPLICATION", "--dont-use-padding", "--", to)
	if err != nil {
		return err
	}
	made, err := readHeader(to)
	if err != nil {
		return fmt.Errorf("what flac made can't be read: %w", err)
	}
	said, err := taglib.ReadProperties(from)
	if err != nil {
		return fmt.Errorf("reading its length: %w", err)
	}
	switch {
	case made.md5 == [16]byte{}:
		return errors.New("flac didn't say what audio it was given")
	case made.rate != int(said.SampleRate) || made.channels != int(said.Channels):
		return errors.New("flac changed the format of the audio")
	case said.Length-duration(made.samples, made.rate) > lengthSlack:
		return errors.New("it has less audio than it says, so it may be cut")
	case duration(made.samples, made.rate)-said.Length > lengthSlack:
		return errors.New("it has more audio than it says")
	}
	// Decoding has to give the samples that flac was given.
	return testFLAC(to, made)
}
