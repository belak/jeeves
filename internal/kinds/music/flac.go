package music

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"go.senan.xyz/taglib"

	"github.com/belak/jeeves/internal/core"
)

// header is what the metadata in front of a FLAC's audio says.
type header struct {
	id3v2 int64 // the size of an ID3v2 tag in front, or 0
	md5   [16]byte
	tags  map[string][]string // the Vorbis comments, by name in upper case
}

// The types of metadata block that matter here.
const (
	streamInfoBlock = 0
	commentBlock    = 4
)

// readFLAC reads a file's tags through TagLib, and checks that they are what
// the file holds, since TagLib can hide damage.
func readFLAC(path string) (core.FileData, error) {
	head, err := readHeader(path)
	if err != nil {
		return core.FileData{}, err
	}
	if head.md5 == [16]byte{} {
		return core.FileData{}, errors.New(
			"it has no audio MD5 in its header, which can't be calculated yet")
	}
	tags, err := readTags(path, head.tags)
	if err != nil {
		return core.FileData{}, err
	}
	fields, extra := split(tags, schema)
	if head.id3v2 > 0 {
		extra = append(extra, core.Extra{
			Name:  "ID3v2 tag",
			Value: core.Text(fmt.Sprintf("%d bytes", head.id3v2)),
		})
	}
	return core.FileData{
		Fields:   fields,
		Extra:    extra,
		HashType: core.HashQuick,
		Hash:     core.ContentHash(fmt.Sprintf("flac-md5:%x", head.md5)),
	}, nil
}

// readTags returns TagLib's values for the comments of a file. TagLib leaves
// out empty ones, so a name with only those has a single empty value.
func readTags(
	path string, comments map[string][]string,
) (map[string][]string, error) {
	tags := map[string][]string{}
	filled := map[string][]string{}
	for name, values := range comments {
		values = slices.DeleteFunc(slices.Clone(values), func(v string) bool {
			return v == ""
		})
		if len(values) == 0 {
			tags[name] = []string{""}
		} else {
			filled[name] = values
		}
	}
	// Without comments of its own, TagLib would give those of an ID3 tag.
	if len(filled) == 0 {
		return tags, nil
	}
	read, err := taglib.ReadTags(path)
	if err != nil {
		return nil, fmt.Errorf("reading tags: %w", err)
	}
	for name, values := range filled {
		if !slices.Equal(read[name], values) {
			return nil, fmt.Errorf("the tag %s can't be read as it is", name)
		}
		tags[name] = read[name]
	}
	return tags, nil
}

func readHeader(path string) (header, error) {
	file, err := os.Open(path)
	if err != nil {
		return header{}, err
	}
	defer file.Close()

	var head header
	var start [10]byte
	if _, err := io.ReadFull(file, start[:]); err != nil {
		return header{}, errors.New("not a FLAC file")
	}
	head.id3v2 = id3v2Size(start[:])
	if _, err := file.Seek(head.id3v2, io.SeekStart); err != nil {
		return header{}, err
	}
	var marker [4]byte
	if _, err := io.ReadFull(file, marker[:]); err != nil ||
		string(marker[:]) != "fLaC" {
		return header{}, errors.New("not a FLAC file")
	}

	cut := errors.New("its metadata is cut off")
	described, commented := false, false
	for last := false; !last; {
		var block [4]byte
		if _, err := io.ReadFull(file, block[:]); err != nil {
			return header{}, cut
		}
		last = block[0]&0x80 != 0
		kind := block[0] & 0x7f
		size := int64(binary.BigEndian.Uint32(block[:]) & 0xffffff)
		if !described && (kind != streamInfoBlock || size != 34) {
			return header{}, errors.New("the audio isn't described")
		}
		if described && kind != commentBlock {
			if _, err := file.Seek(size, io.SeekCurrent); err != nil {
				return header{}, err
			}
			continue
		}
		content := make([]byte, size)
		if _, err := io.ReadFull(file, content); err != nil {
			return header{}, cut
		}
		if !described {
			described = true
			copy(head.md5[:], content[18:])
			continue
		}
		if commented {
			return header{}, errors.New("it has two blocks of comments")
		}
		commented = true
		if head.tags, err = parseComments(content); err != nil {
			return header{}, err
		}
	}
	return head, nil
}

// id3v2Size returns the size of an ID3v2 tag at the start of a file, or 0.
// start holds at least 10 bytes of it.
func id3v2Size(start []byte) int64 {
	if string(start[:3]) != "ID3" {
		return 0
	}
	// The size uses seven bits of each byte, and leaves out the header and the
	// footer that a flag announces.
	var size int64
	for _, b := range start[6:10] {
		size = size<<7 | int64(b&0x7f)
	}
	size += 10
	if start[5]&0x10 != 0 {
		size += 10
	}
	return size
}

// splitComments takes a Vorbis comment block apart, and refuses any damage.
func splitComments(data []byte) (vendor string, comments []string, err error) {
	damaged := errors.New("its comments are damaged")
	next := func() (int, bool) {
		if len(data) < 4 {
			return 0, false
		}
		n := binary.LittleEndian.Uint32(data)
		data = data[4:]
		return int(n), true
	}
	text := func() (string, bool) {
		n, ok := next()
		if !ok || n > len(data) {
			return "", false
		}
		s := string(data[:n])
		data = data[n:]
		return s, true
	}

	vendor, ok := text() // the encoder's name
	if !ok {
		return "", nil, damaged
	}
	count, ok := next()
	if !ok {
		return "", nil, damaged
	}
	for range count {
		comment, ok := text()
		if !ok {
			return "", nil, damaged
		}
		comments = append(comments, comment)
	}
	if len(data) != 0 {
		return "", nil, damaged
	}
	return vendor, comments, nil
}

// parseComments reads the tags in a Vorbis comment block. Pictures aren't read
// yet, and the channel mask is kept by every command, so neither is returned.
func parseComments(data []byte) (map[string][]string, error) {
	_, comments, err := splitComments(data)
	if err != nil {
		return nil, err
	}
	tags := map[string][]string{}
	for _, comment := range comments {
		if !utf8.ValidString(comment) {
			return nil, fmt.Errorf("a comment isn't UTF-8: %q", comment)
		}
		name, value, ok := strings.Cut(comment, "=")
		outside := func(r rune) bool { return r < ' ' || r > '}' }
		if !ok || name == "" || strings.ContainsFunc(name, outside) {
			return nil, fmt.Errorf("a comment has no valid name: %q", comment)
		}
		if !keptAsStored(comment) {
			name = strings.ToUpper(name)
			tags[name] = append(tags[name], value)
		}
	}
	return tags, nil
}
