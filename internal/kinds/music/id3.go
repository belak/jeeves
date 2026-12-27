package music

// Finding ID3v2 tags, which lie around the audio.

import (
	"bytes"
	"errors"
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
