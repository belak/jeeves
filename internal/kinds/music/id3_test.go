package music

import (
	"encoding/binary"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func syncBytes(n int) string {
	return string(appendSyncsafe(nil, n))
}

// id3Frames builds a frame of each version, with the given ID and body.
func id3Frame2(id, body string) string {
	n := len(body)
	return id + string([]byte{byte(n >> 16), byte(n >> 8), byte(n)}) + body
}

func id3Frame3(id, flags, body string) string {
	size := binary.BigEndian.AppendUint32(nil, uint32(len(body)))
	return id + string(size) + flags + body
}

func id3Frame4(id, flags, body string) string {
	return id + syncBytes(len(body)) + flags + body
}

func id3Tag2(version byte, flags byte, content string) []byte {
	return []byte("ID3" + string([]byte{version, 0, flags}) +
		syncBytes(len(content)) + content)
}

const noFlags = "\x00\x00"

type decoded struct {
	label, name string
	values      []string
}

func decodeAll(t *testing.T, data []byte) []decoded {
	t.Helper()
	tag, size, err := parseID3v2(data)
	assert.NoError(t, err)
	assert.Equal(t, len(data), size)
	var out []decoded
	for _, frame := range tag.frames {
		label, name, values, _ := frame.decode()
		out = append(out, decoded{label, name, values})
	}
	return out
}

func TestID3v2Versions(t *testing.T) {
	t.Parallel()
	// "é" in UTF-16 with each byte order, and two values.
	utf16 := "\x01\xff\xfe\xe9\x00\x00\x00\xfe\xff\x00a"
	extended3 := "\x00\x00\x00\x06\x00\x00\x00\x00\x00\x00"
	extended4 := "\x00\x00\x00\x06\x01\x00"
	for name, c := range map[string]struct {
		data []byte
		want []decoded
	}{
		"2.2": {
			id3Tag2(2, 0, id3Frame2("TT2", "\x00T")+
				id3Frame2("TXX", "\x00MusicBrainz Album Id\x00x")+
				id3Frame2("COM", "\x00eng\x00hi")+
				id3Frame2("ZZZ", "?")+"\x00\x00\x00\x00"),
			[]decoded{
				{"TIT2", "TITLE", []string{"T"}},
				{"TXXX MusicBrainz Album Id", "MUSICBRAINZ_ALBUMID",
					[]string{"x"}},
				{"COMM", "COMMENT", []string{"hi"}},
				{"ZZZ", "", nil},
			},
		},
		"2.3 with an extended header": {
			id3Tag2(3, 0x40, extended3+
				id3Frame3("TYER", noFlags, "\x001959")+
				id3Frame3("TPE1", noFlags, utf16)+
				id3Frame3("PRIV", noFlags, "o\x00d")),
			[]decoded{
				{"TYER", "DATE", []string{"1959"}},
				{"TPE1", "ARTIST", []string{"é", "a"}},
				{"PRIV", "", nil},
			},
		},
		"2.3 unsynchronized": {
			// Sizes count the bytes before 0 is put after 0xff.
			id3Tag2(3, 0x80, "TIT2\x00\x00\x00\x03\x00\x00\x00\xff\x00\xe0"),
			[]decoded{{"TIT2", "TITLE", []string{"ÿà"}}},
		},
		"2.4": {
			id3Tag2(4, 0x40, extended4+
				id3Frame4("TIT2", noFlags, "\x03a\x00b\x00")+
				id3Frame4("TCOM", "\x00\x02", "\x00\xff\x00\xe0")+
				id3Frame4("TALB", "\x00\x41", "g\x00\x00\x00\x02\x00A")+
				id3Frame4("COMM", noFlags, "\x03engfoo\x00c")+
				id3Frame4("USLT", noFlags, "\x03engLYRICS\x00la")+
				id3Frame4("UFID", noFlags, "http://musicbrainz.org\x00id")+
				id3Frame4("TIT3", "\x00\x08", "zipped")+
				id3Frame4("TPE1", noFlags, "")+
				id3Frame4("WXXX", noFlags, "\x03home\x00http://a")+
				strings.Repeat("\x00", 20)),
			[]decoded{
				{"TIT2", "TITLE", []string{"a", "b"}},
				{"TCOM", "COMPOSER", []string{"ÿà"}},
				{"TALB", "ALBUM", []string{"A"}},
				{"COMM foo", "COMMENT:FOO", []string{"c"}},
				{"USLT LYRICS", "LYRICS", []string{"la"}},
				{"UFID", "MUSICBRAINZ_TRACKID", []string{"id"}},
				{"TIT3", "", nil},
				{"WXXX home", "URL:HOME", []string{"http://a"}},
			},
		},
	} {
		assert.Equal(t, c.want, decodeAll(t, c.data), "%s", name)
	}
}

func TestDamagedID3v2(t *testing.T) {
	t.Parallel()
	title := id3Frame4("TIT2", noFlags, "\x03abc")
	for name, data := range map[string][]byte{
		"cut off":      id3Tag2(4, 0, title)[:14],
		"version":      id3Tag2(5, 0, title),
		"frame size":   id3Tag2(4, 0, "TIT2\x00\x00\x00\x7f"+noFlags+"x"),
		"size bytes":   id3Tag2(4, 0, "TIT2\x00\x00\x00\x80"+noFlags+"x"),
		"frame ID":     id3Tag2(4, 0, title+"tit2\x00\x00\x00\x00\x00\x00"),
		"padding":      id3Tag2(4, 0, title+"\x00\x00junk"),
		"short header": id3Tag2(4, 0, title+"TIT2"),
		"compressed":   id3Tag2(2, 0x40, "xxxx"),
		"extended":     id3Tag2(3, 0x40, "\x00\x00\x01\x00"),
	} {
		_, _, err := parseID3v2(data)
		assert.Error(t, err, "%s", name)
	}
}

func TestAudioLiesBetweenTheTags(t *testing.T) {
	t.Parallel()
	audio := "\xff\xfb\x01\x02\x03\x04\x05\x06"
	id3v2 := string(id3Tag2(4, 0, "\x00\x00\x00\x00\x00"))
	// A header, an empty item, and a footer.
	ape := "APETAGEX\xd0\x07\x00\x00\x2a\x00\x00\x00\x01\x00\x00\x00"
	header := ape + "\x00\x00\x00\xa0\x00\x00\x00\x00\x00\x00\x00\x00"
	footer := ape + "\x00\x00\x00\x80\x00\x00\x00\x00\x00\x00\x00\x00"
	items := "\x00\x00\x00\x00\x00\x00\x00\x00k\x00"
	ape = header + items + footer
	appended := "ID3\x04\x00\x10\x00\x00\x00\x00" +
		"3DI\x04\x00\x10\x00\x00\x00\x00"
	id3v1 := "TAG" + strings.Repeat("\x00", 125)

	for _, c := range []struct{ before, after string }{
		{"", ""},
		{id3v2, ""},
		{id3v2 + id3v2, id3v1},
		{id3v2, ape + id3v1},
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
		"\x00\x00" + audio,
		audio + footer,
		audio + "3DI\x04\x00\x10\x00\x00\x00\x7f",
	} {
		_, err := splitMP3([]byte(bad))
		assert.Error(t, err, "%q", bad)
	}
}

func TestUnclearUnsynchronizationIsRefused(t *testing.T) {
	for _, test := range []struct {
		name string
		body string
		want string // empty if it is refused
	}{
		{"done", "a\xff\x00\x00b\xff\x00\xe0c", "a\xff\x00b\xff\xe0c"},
		{"done at the end", "a\xff\x00", "a\xff"},
		{"not done", "a\xff\xe0b\xff\x00c", "a\xff\xe0b\xff\x00c"},
		{"unclear", "a\xff\x00b", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			frame := id3Frame{id: "APIC", body: []byte(test.body)}
			err := frame.synchronize(-1)
			if test.want == "" {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, test.want, string(frame.body))
		})
	}
}
