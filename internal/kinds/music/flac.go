package music

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/mewkiz/flac/meta"
	"go.senan.xyz/taglib"

	"github.com/belak/jeeves/internal/core"
)

// header is what a FLAC file says about itself.
type header struct {
	// The FLAC lies between start and end, with ID3v2 tags before it and other
	// tags after it. audio is where its metadata ends.
	start, audio, end int64
	tags              []string // the names of those after it

	md5     [16]byte
	rate    int    // samples in a second
	samples uint64 // in each channel, or 0 if not known

	channels, bits int
}

// keptComments aren't tags, and stay as stored: the channel mask says which
// speakers are meant, and the others are pictures.
var keptComments = []string{
	channelMask, "METADATA_BLOCK_PICTURE", "COVERART",
}

const channelMask = "WAVEFORMATEXTENSIBLE_CHANNEL_MASK"

// readFLAC reads a file's tags through TagLib.
func readFLAC(path string) (core.FileData, error) {
	head, err := readHeader(path)
	if err != nil {
		return core.FileData{}, err
	}
	tags, err := taglib.ReadTags(path)
	if err != nil {
		return core.FileData{}, fmt.Errorf("reading tags: %w", err)
	}
	// The same samples sound different when played another way.
	shape := fmt.Sprintf("%d/%d/%d/%s", head.rate, head.channels, head.bits,
		strings.Join(tags[channelMask], ","))
	for _, name := range keptComments {
		delete(tags, name)
	}
	fields, extra := split(tags, schema)
	if head.start > 0 {
		dropped, err := frontExtra(path, head.start)
		if err != nil {
			return core.FileData{}, err
		}
		extra = append(extra, dropped...)
	}
	end := named{}
	for _, name := range head.tags {
		end[name] = []string{dataValue}
	}
	extra = append(extra, end.extra()...)
	data := core.FileData{Fields: fields, Extra: extra,
		Length: duration(head.samples, head.rate), Shape: shape}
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
	if err == nil && head.md5 == [16]byte{} {
		head, err = decodeFLAC(path, head)
	}
	if err != nil {
		return "", err
	}
	return headerHash(head), nil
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
		return nil, errID3CutOff
	}
	tags, _, err := cutID3v2(data)
	if err != nil {
		return nil, err
	}
	dropped := named{}
	for name, values := range unlisted(tags, nil) {
		if name != unlistable {
			name = "ID3v2 " + name
		}
		dropped[name] = values
	}
	// A tag that holds nothing still goes.
	if len(dropped) == 0 {
		dropped.add("ID3v2 tag", fmt.Sprintf("%d bytes", size))
	}
	return dropped.extra(), nil
}

func readHeader(path string) (header, error) {
	file, err := os.Open(path)
	if err != nil {
		return header{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return header{}, err
	}

	var head header
	notFLAC := errors.New("not a FLAC file")
	for {
		var start [10]byte
		if _, err := file.ReadAt(start[:], head.start); err != nil {
			return header{}, notFLAC
		}
		size := id3v2Size(start[:])
		if size == 0 {
			break
		}
		head.start += size
	}
	if _, err := file.Seek(head.start, io.SeekStart); err != nil {
		return header{}, err
	}
	in := bufio.NewReader(file)
	var marker [4]byte
	if _, err := io.ReadFull(in, marker[:]); err != nil ||
		string(marker[:]) != "fLaC" {
		return header{}, notFLAC
	}

	cut := errors.New("its metadata is cut off")
	head.audio = head.start + 4
	commented := false
	for first, last := true, false; !last; first = false {
		block, err := meta.New(in)
		if err != nil {
			return header{}, cut
		}
		if first && (block.Type != meta.TypeStreamInfo || block.Length != 34) {
			return header{}, errors.New("the audio isn't described")
		}
		switch block.Type {
		case meta.TypeStreamInfo:
			if err := block.Parse(); err != nil {
				return header{}, fmt.Errorf("the audio isn't described: %w", err)
			}
			stream := block.Body.(*meta.StreamInfo)
			head.md5 = stream.MD5sum
			head.rate = int(stream.SampleRate)
			head.samples = stream.NSamples
			head.channels = int(stream.NChannels)
			head.bits = int(stream.BitsPerSample)
		case meta.TypeVorbisComment:
			// Only one would be rewritten.
			if commented {
				return header{}, errors.New("it has two blocks of comments")
			}
			commented = true
			if err := checkComments(block); err != nil {
				return header{}, err
			}
		case meta.TypePicture:
			// metaflac would refuse to write the file.
			if err := block.Parse(); err != nil {
				return header{}, errors.New("it has a picture that can't be kept")
			}
		}
		if err := block.Skip(); err != nil {
			return header{}, cut
		}
		head.audio += 4 + block.Length
		last = block.IsLast
	}
	if head.audio > info.Size() {
		return header{}, cut
	}
	for head.end = info.Size(); ; {
		start, name, err := cutEndTag(file, head.end)
		if err != nil || name == "" {
			return head, err
		}
		head.end = start
		if !slices.Contains(head.tags, name) {
			head.tags = append(head.tags, name)
		}
	}
}

// checkComments refuses comments that TagLib would read as something else,
// such as a value that it would end at a NUL.
func checkComments(block *meta.Block) error {
	if err := block.Parse(); err != nil {
		return fmt.Errorf("its comments are damaged: %w", err)
	}
	for _, tag := range block.Body.(*meta.VorbisComment).Tags {
		if !utf8.ValidString(tag[0]+tag[1]) || strings.ContainsRune(tag[1], 0) {
			return fmt.Errorf("the tag %s can't be read as it is",
				strings.ToUpper(tag[0]))
		}
	}
	return nil
}
