package music

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"go.senan.xyz/taglib"

	"github.com/belak/jeeves/internal/core"
)

const paddingBlock = 1

// maxBlock is the most that a metadata block can hold.
const maxBlock = 1<<24 - 1

type block struct {
	kind byte
	data []byte
}

// flacFile is a FLAC taken apart, without any ID3v2 tag in front.
type flacFile struct {
	blocks []block
	audio  []byte // everything after the metadata, without ID3v1 tags
	id3v1  bool   // whether there were any
}

func readBlocks(path string) (flacFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return flacFile{}, err
	}
	damaged := errors.New("its metadata is cut off")
	if len(data) < 10 {
		return flacFile{}, errors.New("not a FLAC file")
	}
	for len(data) >= 10 && id3v2Size(data) > 0 {
		data = data[min(id3v2Size(data), int64(len(data))):]
	}
	data, ok := bytes.CutPrefix(data, []byte("fLaC"))
	if !ok {
		return flacFile{}, errors.New("not a FLAC file")
	}
	var out flacFile
	for last := false; !last; {
		if len(data) < 4 {
			return out, damaged
		}
		last = data[0]&0x80 != 0
		size := int(binary.BigEndian.Uint32(data) & maxBlock)
		if size > len(data)-4 {
			return out, damaged
		}
		out.blocks = append(out.blocks, block{data[0] & 0x7f, data[4 : 4+size]})
		data = data[4+size:]
	}
	for {
		rest, tag := cutID3v1(data)
		if tag == nil {
			break
		}
		data, out.id3v1 = rest, true
	}
	out.audio = data
	return out, nil
}

func (f flacFile) write(path string) error {
	out := []byte("fLaC")
	for i, b := range f.blocks {
		if len(b.data) > maxBlock {
			return errors.New("its metadata is too large")
		}
		header := uint32(b.kind)<<24 | uint32(len(b.data))
		if i == len(f.blocks)-1 {
			header |= 1 << 31
		}
		out = binary.BigEndian.AppendUint32(out, header)
		out = append(out, b.data...)
	}
	return os.WriteFile(path, append(out, f.audio...), 0o600)
}

// others are the blocks that writing tags has no business with.
func (f flacFile) others() []block {
	return slices.DeleteFunc(slices.Clone(f.blocks), func(b block) bool {
		return b.kind == commentBlock || b.kind == paddingBlock
	})
}

// comments returns the block of comments, taken apart, if there is one.
func (f flacFile) comments() (vendor string, comments []string, err error) {
	i := slices.IndexFunc(f.blocks, func(b block) bool {
		return b.kind == commentBlock
	})
	if i < 0 {
		return "", nil, nil
	}
	return splitComments(f.blocks[i].data)
}

// keptAsStored says whether a comment isn't a tag, and so has to stay byte for
// byte: a picture, or the channel mask that says which speakers are meant.
func keptAsStored(comment string) bool {
	name, _, _ := strings.Cut(comment, "=")
	switch strings.ToUpper(name) {
	case "WAVEFORMATEXTENSIBLE_CHANNEL_MASK",
		"METADATA_BLOCK_PICTURE", "COVERART":
		return true
	}
	return false
}

// Write replaces a file's tags with these fields. The audio and pictures stay.
func (Kind) Write(path string, fields core.Fields) error {
	tags, err := tagsFor(fields)
	if err != nil {
		return err
	}
	switch extension(path) {
	case ".flac":
		return writeFLAC(path, tags)
	case ".mp3":
		return writeMP3(path, tags)
	}
	return errors.New("not a FLAC or MP3 file")
}

// writeFLAC replaces a FLAC's tags. Everything else stays, apart from ID3
// tags.
func writeFLAC(path string, tags map[string][]string) error {
	original, err := readBlocks(path)
	if err != nil {
		return err
	}
	_, stored, err := original.comments()
	if err != nil {
		return err
	}
	if err := original.write(path); err != nil {
		return err
	}
	if err := taglib.WriteTags(path, tags, taglib.Clear); err != nil {
		return fmt.Errorf("writing tags: %w", err)
	}

	// TagLib renames some comments and drops what it can't read, so only the
	// tags are taken from what it wrote.
	written, err := readBlocks(path)
	if err != nil {
		return err
	}
	if !slices.EqualFunc(original.others(), written.others(), sameBlock) {
		return errors.New("it has metadata that can't be kept")
	}
	vendor, comments, err := written.comments()
	if err != nil {
		return err
	}
	comments = slices.DeleteFunc(comments, keptAsStored)
	for _, comment := range stored {
		if keptAsStored(comment) {
			comments = append(comments, comment)
		}
	}
	i := slices.IndexFunc(written.blocks, func(b block) bool {
		return b.kind == commentBlock
	})
	if i < 0 {
		return errors.New("its tags weren't written")
	}
	written.blocks[i].data = joinComments(vendor, comments)
	written.audio = original.audio
	if err := written.write(path); err != nil {
		return err
	}
	if err := checkKept(path, original); err != nil {
		return err
	}
	// The end of the audio can look like an ID3v1 tag, which flac would find.
	if original.id3v1 {
		return runProgram(nil, nil, "flac", "--test", "--silent", "--", path)
	}
	return nil
}

func sameBlock(a, b block) bool {
	return a.kind == b.kind && bytes.Equal(a.data, b.data)
}

// checkKept reads a written file back, and compares everything but its tags
// with the original. The audio's hash can't tell, since it is only the one in
// the header.
func checkKept(path string, original flacFile) error {
	written, err := readBlocks(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(written.audio, original.audio) {
		return errors.New("writing tags changed the audio")
	}
	if !slices.EqualFunc(original.others(), written.others(), sameBlock) {
		return errors.New("writing tags changed other metadata")
	}
	return nil
}

// tagsFor returns the tags that hold these fields.
func tagsFor(fields core.Fields) (map[string][]string, error) {
	tags := map[string][]string{}
	for _, field := range tagFields {
		var values []string
		switch v := fields[field.name].(type) {
		case nil:
			continue
		case core.Text:
			values = []string{string(v)}
		case core.Int:
			values = []string{strconv.FormatInt(int64(v), 10)}
		case core.Bool:
			values = []string{"1"}
		case core.List:
			values = v
		}
		for _, value := range values {
			// TagLib would cut or split these.
			if strings.ContainsAny(value, "\x00\v") {
				return nil, fmt.Errorf(
					"%s has a character that can't be written", field.name)
			}
		}
		tags[field.spellings[0]] = values
	}
	return tags, nil
}

func joinComments(vendor string, comments []string) []byte {
	var out []byte
	text := func(s string) {
		out = binary.LittleEndian.AppendUint32(out, uint32(len(s)))
		out = append(out, s...)
	}
	text(vendor)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(comments)))
	for _, comment := range comments {
		text(comment)
	}
	return out
}
