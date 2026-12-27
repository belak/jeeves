package music

import (
	"encoding/binary"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func syncBytes(n int) string {
	return string([]byte{byte(n >> 21 & 127), byte(n >> 14 & 127),
		byte(n >> 7 & 127), byte(n & 127)})
}

func id3Tag2(version byte, flags byte, content string) []byte {
	return []byte("ID3" + string([]byte{version, 0, flags}) +
		syncBytes(len(content)) + content)
}

// apeTag builds an APE tag with one item, whose footer says what size it has.
func apeTag(header bool, size int) string {
	part := func(flags uint32) string {
		out := []byte("APETAGEX")
		out = binary.LittleEndian.AppendUint32(out, 2000)
		out = binary.LittleEndian.AppendUint32(out, uint32(size))
		out = binary.LittleEndian.AppendUint32(out, 1)
		out = binary.LittleEndian.AppendUint32(out, flags)
		return string(append(out, make([]byte, 8)...))
	}
	item := "\x00\x00\x00\x00\x00\x00\x00\x00k\x00"
	if !header {
		return item + part(0)
	}
	return part(1<<31|1<<29) + item + part(1<<31)
}

func TestAudioLiesBetweenTheTags(t *testing.T) {
	t.Parallel()
	audio := "\xff\xfb\x01\x02\x03\x04\x05\x06"
	id3v2 := string(id3Tag2(4, 0, "\x00\x00\x00\x00\x00"))
	ape := apeTag(true, 10+32)
	appended := "ID3\x04\x00\x10\x00\x00\x00\x00" +
		"3DI\x04\x00\x10\x00\x00\x00\x00"
	id3v1 := "TAG" + strings.Repeat("\x00", 125)
	enhanced := "TAG+" + strings.Repeat("\x00", 223)
	lyrics := "LYRICSBEGINla000013LYRICS200"

	for _, c := range []struct{ before, after string }{
		{"", ""},
		{id3v2, ""},
		{id3v2 + id3v2, id3v1},
		{id3v2, ape + id3v1},
		{"", apeTag(false, 10+32)},
		{"", lyrics + id3v1},
		{"", enhanced + id3v1},
		{"", appended},
		{"", appended + ape},
	} {
		got, err := splitMP3([]byte(c.before + audio + c.after))
		assert.NoError(t, err, "%q %q", c.before, c.after)
		assert.Equal(t, audio, string(got.audio), "%q %q", c.before, c.after)
	}

	for _, bad := range []string{
		"not audio",
		"",
		id3v2,
		id3v2[:12],
		"ID3",
		"\x00\x00" + audio,
		audio + ape[len(ape)-32:], // its header is missing
		// A footer that claims some of the audio, or too little.
		audio + apeTag(false, 10+32+4),
		audio + apeTag(false, 8+32),
		audio + apeTag(true, 1000),
		audio + "LYRICS200",
		audio + "3DI\x04\x00\x10\x00\x00\x00\x7f",
	} {
		_, err := splitMP3([]byte(bad))
		assert.Error(t, err, "%q", bad)
	}
}
