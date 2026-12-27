package music

// Listing what ID3v2 tags hold that TagLib leaves out without saying so.

import (
	"bytes"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/bogem/id3v2/v2"
)

var errID3CutOff = errors.New("its ID3v2 tag is cut off")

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
	if start[3] == 4 && start[5]&0x10 != 0 {
		size += 10
	}
	return size
}

// cutID3v2 takes the ID3v2 tags off the start of data.
func cutID3v2(data []byte) (tags [][]byte, rest []byte, err error) {
	for bytes.HasPrefix(data, []byte("ID3")) {
		if len(data) < 10 || id3v2Size(data) > int64(len(data)) {
			return nil, nil, errID3CutOff
		}
		size := id3v2Size(data)
		tags, data = append(tags, data[:size]), data[size:]
	}
	return tags, data, nil
}

// parseFrames returns a tag's frames by ID, unless bogem/id3v2 can't read it.
func parseFrames(tag []byte) (map[string][]id3v2.Framer, bool) {
	// It neither undoes unsynchronization nor skips an extended header.
	if tag[5]&0xc0 != 0 {
		return nil, false
	}
	parsed, err := id3v2.ParseReader(
		bytes.NewReader(tag), id3v2.Options{Parse: true})
	if err != nil {
		return nil, false
	}
	return parsed.AllFrames(), true
}

// unlistable is the name for a tag whose frames aren't known.
const unlistable = "other ID3v2 data"

// unlisted returns what the frames of these tags hold that isn't among the
// values that TagLib read, by frame.
func unlisted(tags [][]byte, read map[string][]string) named {
	left := map[string]int{}
	for _, values := range read {
		for _, value := range values {
			left[value]++
		}
	}
	// TagLib makes ID3v2.3's year and day into one date.
	merged := len(read["DATE"]) == 1 && len(read["DATE"][0]) == len("2006-01-02")

	out := named{}
	for _, tag := range tags {
		frames, ok := parseFrames(tag)
		if !ok {
			out.add(unlistable, "(can't be listed)")
		}
		for _, id := range slices.Sorted(maps.Keys(frames)) {
			if merged && (id == "TYER" || id == "TDAT") {
				continue
			}
			for _, frame := range frames[id] {
				description, text, ok := frameText(id, frame)
				label := id
				if description != "" {
					label += " " + description
				}
				if !ok {
					out.add(label, dataValue)
					continue
				}
				// A UTF-16 value after another keeps its byte order mark.
				text = strings.ReplaceAll(text, "\ufeff", "")
				// TagLib turns a numbered genre, such as (17), into its name.
				numbered := id == "TCON" && len(read["GENRE"]) > 0
				for value := range strings.SplitSeq(text, "\x00") {
					switch {
					case numbered && strings.IndexAny(
						strings.TrimPrefix(value, "("), "0123456789") == 0:
					case left[value] > 0:
						left[value]--
					case value != "":
						out.add(label, value)
					}
				}
			}
		}
	}
	return out
}

// frameText returns a frame's description and text. ok is false if it holds
// something else.
func frameText(id string, frame id3v2.Framer) (description, text string, ok bool) {
	switch f := frame.(type) {
	case id3v2.TextFrame:
		return "", f.Text, true
	case id3v2.UserDefinedTextFrame:
		return f.Description, f.Value, true
	case id3v2.CommentFrame:
		return f.Description, f.Text, true
	case id3v2.UnsynchronisedLyricsFrame:
		return f.ContentDescriptor, f.Lyrics, true
	case id3v2.UFIDFrame:
		return "", string(f.Identifier),
			f.OwnerIdentifier == "http://musicbrainz.org"
	case id3v2.UnknownFrame:
		// A URL is stored as it is.
		return "", string(f.Body), id[0] == 'W' && id != "WXXX"
	}
	return "", "", false
}
