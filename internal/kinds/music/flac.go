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
	id3v2 int64    // the size of an ID3v2 tag in front, or 0
	id3v1 [][]byte // ID3v1 tags at the end
	end   int64    // where those start, or the size of the file

	md5      [16]byte
	rate     int // samples in a second
	channels int
	depth    int
	samples  uint64              // in each channel, or 0 if not known
	tags     map[string][]string // the Vorbis comments, by name in upper case
}

// The types of metadata block that matter here.
const (
	streamInfoBlock = 0
	commentBlock    = 4
	pictureBlock    = 6
)

// readFLAC reads a file's tags through TagLib, and checks that they are what
// the file holds, since TagLib can hide damage.
func readFLAC(path string) (core.FileData, error) {
	head, err := readHeader(path)
	if err != nil {
		return core.FileData{}, err
	}
	tags, err := readTags(path, head.tags)
	if err != nil {
		return core.FileData{}, err
	}
	fields, extra := split(tags, schema)
	if head.id3v2 > 0 {
		dropped, err := frontExtra(path, head.id3v2)
		if err != nil {
			return core.FileData{}, err
		}
		extra = append(extra, dropped...)
	}
	old := named{}
	for _, tag := range head.id3v1 {
		for _, field := range id3v1Extra(tag) {
			old.add(field[0], field[1])
		}
	}
	extra = append(extra, old.extra()...)
	data := core.FileData{Fields: fields, Extra: extra,
		Length: duration(head.samples, head.rate)}
	if head.md5 == [16]byte{} {
		data.HashType = core.HashSlow
	} else {
		data.Hash = headerHash(head)
	}
	return data, nil
}

func headerHash(head header) core.ContentHash {
	return core.ContentHash(fmt.Sprintf("flac-md5:%x", head.md5))
}

// hashFLAC returns the audio MD5, which is calculated if the header has none.
func hashFLAC(path string) (core.ContentHash, error) {
	head, err := readHeader(path)
	if err != nil {
		return "", err
	}
	if head.md5 != [16]byte{} {
		return headerHash(head), nil
	}
	return hashSamples(path, head)
}

// frontExtra lists what the ID3v2 tags in front of a FLAC hold.
func frontExtra(path string, size int64) ([]core.Extra, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data := make([]byte, size)
	if _, err := io.ReadFull(file, data); err != nil {
		return nil, errors.New("its ID3v2 tag is cut off")
	}
	var tags []id3Tag
	for len(data) > 0 {
		tag, length, err := parseID3v2(data)
		if err != nil {
			return nil, err
		}
		tags, data = append(tags, tag), data[length:]
	}
	dropped := named{}
	several := countComments(tags)
	for _, tag := range tags {
		for _, frame := range tag.frames {
			if frame.id == "APIC" {
				dropped.add("ID3v2 picture",
					fmt.Sprintf("%d bytes", len(frame.body)))
				continue
			}
			label, name, values, ok := frame.decode()
			if name == "" {
				name = label
			}
			if !ok {
				values = []string{dataValue}
			}
			if len(values) > 0 {
				dropped.add("ID3v2 "+name+several.language(frame), values...)
			}
		}
	}
	// A tag that holds nothing still goes.
	if len(dropped) == 0 {
		dropped.add("ID3v2 tag", fmt.Sprintf("%d bytes", size))
	}
	return dropped.extra(), nil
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
	for {
		var start [10]byte
		if _, err := file.ReadAt(start[:], head.id3v2); err != nil {
			return header{}, errors.New("not a FLAC file")
		}
		size := id3v2Size(start[:])
		if size == 0 {
			break
		}
		head.id3v2 += size
	}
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
		if described && kind != commentBlock && kind != pictureBlock {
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
			// The rate, channels, bit depth, and length take 20, 3, 5, and 36
			// bits.
			info := binary.BigEndian.Uint64(content[10:])
			head.rate = int(info >> 44)
			head.channels = int(info>>41&7) + 1
			head.depth = int(info>>36&31) + 1
			head.samples = info & (1<<36 - 1)
			continue
		}
		if kind == pictureBlock {
			if !isPicture(content) {
				return header{}, errors.New(
					"it has a picture that can't be kept")
			}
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
	return head, head.findID3v1(file)
}

// findID3v1 looks for ID3v1 tags at the end of the file.
func (h *header) findID3v1(file *os.File) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	h.end = info.Size()
	for h.end >= 128 {
		tag := make([]byte, 128)
		if _, err := file.ReadAt(tag, h.end-128); err != nil {
			return err
		}
		if _, found := cutID3v1(tag); found == nil {
			break
		}
		h.id3v1 = append(h.id3v1, tag)
		h.end -= 128
	}
	return nil
}

// isPicture says whether a picture block holds what its lengths say, which
// TagLib would otherwise drop.
func isPicture(data []byte) bool {
	ok := true
	skip := func(n int) {
		if ok = ok && n >= 0 && n <= len(data); ok {
			data = data[n:]
		}
	}
	length := func() int {
		if len(data) < 4 {
			ok = false
			return 0
		}
		n := int(binary.BigEndian.Uint32(data))
		data = data[4:]
		return n
	}
	skip(4)        // the type
	skip(length()) // the MIME type
	skip(length()) // the description
	skip(16)       // the size and colors
	n := length()
	return ok && n == len(data)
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
