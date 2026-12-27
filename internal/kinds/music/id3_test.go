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

func id3Frame3(id, body string) string {
	size := binary.BigEndian.AppendUint32(nil, uint32(len(body)))
	return id + string(size) + "\x00\x00" + body
}

func id3Frame4(id, body string) string {
	return id + syncBytes(len(body)) + "\x00\x00" + body
}

func id3Tag2(version byte, flags byte, content string) []byte {
	return []byte("ID3" + string([]byte{version, 0, flags}) +
		syncBytes(len(content)) + content)
}

func TestFramesThatTagLibDidNotReadAreListed(t *testing.T) {
	t.Parallel()
	utf16 := func(s string) string {
		out := "\xff\xfe"
		for _, c := range s {
			out += string([]byte{byte(c), byte(c >> 8)})
		}
		return out
	}
	nul := "\x00\x00"
	v3 := id3Tag2(3, 0,
		id3Frame3("TYER", "\x001959")+
			id3Frame3("TDAT", "\x001708")+
			id3Frame3("TPE1", "\x01"+utf16("é")+nul)+
			id3Frame3("TXXX", "\x01"+utf16("MOOD")+nul+utf16("calm"))+
			id3Frame3("COMM", "\x01eng"+utf16("")+nul+utf16("hi"))+
			id3Frame3("USLT", "\x01eng"+utf16("")+nul+utf16("la"))+
			id3Frame3("PRIV", "o\x00d")+
			id3Frame3("UFID", "http://musicbrainz.org\x00id")+
			id3Frame3("UFID", "other\x00id")+
			id3Frame3("WOAR", "http://a"))
	read := map[string][]string{
		"DATE": {"1959-08-17"}, "ARTIST": {"é"}, "MOOD": {"calm"},
		"COMMENT": {"hi"}, "LYRICS": {"la"}, "MUSICBRAINZ_TRACKID": {"id"},
		"ARTISTWEBPAGE": {"http://a"},
	}
	assert.Equal(t, named{"PRIV": {dataValue}, "UFID": {dataValue}},
		unlisted([][]byte{v3}, read))

	// A value only counts as read as often as TagLib gave it.
	v4 := id3Tag2(4, 0, id3Frame4("TPE1", "\x03A\x00A\x00"))
	assert.Equal(t, named{"TPE1": {"A"}},
		unlisted([][]byte{v4}, map[string][]string{"ARTIST": {"A"}}))

	// TagLib turns a numbered genre into its name.
	rock := map[string][]string{"GENRE": {"Rock"}}
	for _, value := range []string{"(17)", "17", "(17)Rock"} {
		tag := id3Tag2(3, 0, id3Frame3("TCON", "\x00"+value))
		assert.Equal(t, named{}, unlisted([][]byte{tag}, rock), "%s", value)
		assert.Equal(t, named{"TCON": {value}},
			unlisted([][]byte{tag}, nil), "%s", value)
	}

	for name, tag := range map[string][]byte{
		"2.2":             id3Tag2(2, 0, "TT2\x00\x00\x02\x00T"),
		"extended header": id3Tag2(3, 0x40, "\x00\x00\x00\x06\x00\x00\x00\x00"),
		"unsynchronized":  id3Tag2(3, 0x80, id3Frame3("TIT2", "\x00T")),
		"a frame too big": id3Tag2(4, 0, "TIT2\x00\x00\x00\x7f\x00\x00x"),
	} {
		assert.Equal(t, named{unlistable: {"(can't be listed)"}},
			unlisted([][]byte{tag}, nil), "%s", name)
	}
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
