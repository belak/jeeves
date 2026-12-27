package music

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"go.senan.xyz/taglib"

	"github.com/belak/jeeves/internal/core"
)

// mp3File is an MP3 taken apart.
type mp3File struct {
	// id3v2 are the tags in front, then those at the end.
	id3v2   []id3Tag
	leading int // how many of them are in front
	audio   []byte
	id3v1   [][]byte
	ape     []apeItem
	// others are the names of other tags at the end.
	others []string
}

type apeItem struct {
	key, value string
}

func readMP3File(path string) (mp3File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return mp3File{}, err
	}
	return splitMP3(data)
}

// splitMP3 finds the audio frames, which lie between any tags at the start and
// the end.
func splitMP3(data []byte) (mp3File, error) {
	var out mp3File
	for bytes.HasPrefix(data, []byte("ID3")) {
		tag, size, err := parseID3v2(data)
		if err != nil {
			return out, err
		}
		out.id3v2 = append(out.id3v2, tag)
		out.leading++
		data = data[size:]
	}
	for {
		var tagged []byte
		if data, tagged = cutID3v1(data); tagged != nil {
			out.id3v1 = append(out.id3v1, tagged)
			continue
		}
		rest, items, found, err := cutAPE(data)
		if err != nil {
			return out, err
		}
		if found {
			data, out.ape = rest, append(out.ape, items...)
			continue
		}
		rest, name, err := cutOther(data)
		if err != nil {
			return out, err
		}
		if name != "" {
			data, out.others = rest, append(out.others, name)
			continue
		}
		// An ID3v2 tag at the end has a footer.
		if len(data) < 10 || string(data[len(data)-10:len(data)-7]) != "3DI" {
			break
		}
		length, ok := syncsafe(data[len(data)-4:])
		if !ok || length+20 > len(data) {
			return out, errors.New("a tag at the end is cut off")
		}
		start := len(data) - length - 20
		tag, size, err := parseID3v2(data[start:])
		if err != nil || size != length+20 {
			return out, errors.New("a tag at the end is damaged")
		}
		out.id3v2 = slices.Insert(out.id3v2, out.leading, tag)
		data = data[:start]
	}
	if len(data) < 2 || data[0] != 0xff || data[1]&0xe0 != 0xe0 {
		return out, noAudio(data, out.leading > 0)
	}
	out.audio = data
	return out, nil
}

// noAudio says what is wrong with a file whose audio doesn't start where the
// tags end.
func noAudio(data []byte, tagged bool) error {
	for i := 1; i+2 < len(data); i++ {
		// A frame's header, without the values that aren't allowed.
		if data[i] == 0xff && data[i+1]&0xe0 == 0xe0 && data[i+1]&0x18 != 8 &&
			data[i+1]&0x06 != 0 && data[i+2]&0xf0 != 0xf0 &&
			data[i+2]&0x0c != 0x0c {
			where := "at the start of the file, before"
			if tagged {
				where = "between its tags and"
			}
			return fmt.Errorf("there are %d bytes %s the first MPEG frame",
				i, where)
		}
	}
	return errors.New("not an MP3: there is no MPEG frame")
}

// cutOther takes a Lyrics3 or enhanced ID3v1 tag off the end, if there is one,
// and returns its name.
func cutOther(data []byte) ([]byte, string, error) {
	if at := len(data) - 227; at >= 0 && string(data[at:at+4]) == "TAG+" {
		return data[:at], "TAG+", nil
	}
	rest, found := bytes.CutSuffix(data, []byte("LYRICS200"))
	if !found {
		return data, "", nil
	}
	// Six digits give the size of what is before them.
	if at := len(rest) - 6; at >= 0 {
		size, err := strconv.Atoi(string(rest[at:]))
		if start := at - size; err == nil && size > 0 && start >= 0 &&
			bytes.HasPrefix(rest[start:], []byte("LYRICSBEGIN")) {
			return data[:start], "Lyrics3", nil
		}
	}
	return data, "", errors.New("its Lyrics3 tag is damaged")
}

// cutID3v1 takes an ID3v1 tag off the end, if there is one.
func cutID3v1(data []byte) (rest, tag []byte) {
	at := len(data) - 128
	if at < 0 || string(data[at:at+3]) != "TAG" {
		return data, nil
	}
	return data[:at], data[at:]
}

// cutAPE takes an APE tag off the end, if there is one.
func cutAPE(data []byte) ([]byte, []apeItem, bool, error) {
	at := len(data) - 32
	if at < 0 || string(data[at:at+8]) != "APETAGEX" {
		return data, nil, false, nil
	}
	damaged := errors.New("its APE tag is damaged")
	le := binary.LittleEndian
	// The size counts the items and the footer, but not the header.
	size := int(le.Uint32(data[at+12:]))
	count := le.Uint32(data[at+16:])
	start := len(data) - size
	header := le.Uint32(data[at+20:])&(1<<31) != 0
	if header {
		start -= 32
	}
	if size < 32 || start < 0 ||
		header && string(data[start:start+8]) != "APETAGEX" {
		return data, nil, false, damaged
	}
	body := data[len(data)-size : at]
	var items []apeItem
	for range count {
		if len(body) < 8 {
			return data, nil, false, damaged
		}
		length := int(le.Uint32(body))
		binaryValue := le.Uint32(body[4:])&6 == 2
		key, value, ok := bytes.Cut(body[8:], []byte{0})
		if !ok || length < 0 || length > len(value) {
			return data, nil, false, damaged
		}
		item := apeItem{string(key), string(value[:length])}
		if binaryValue {
			item.value = dataValue
		}
		items = append(items, item)
		body = value[length:]
	}
	if len(body) != 0 {
		return data, nil, false, damaged
	}
	return data[:start], items, true, nil
}

// dataValue stands for content that can't be shown as text.
const dataValue = "(data)"

// id3v1Extra lists the fields of an ID3v1 tag, as names and values.
func id3v1Extra(tag []byte) [][2]string {
	text := func(b []byte) string {
		b, _, _ = bytes.Cut(b, []byte{0})
		return strings.TrimRight(latin1(b), " ")
	}
	comment, track := tag[97:127], ""
	// ID3v1.1 keeps the track number at the end of the comment.
	if tag[125] == 0 && tag[126] != 0 {
		comment, track = tag[97:125], strconv.Itoa(int(tag[126]))
	}
	genre := ""
	if tag[127] != 0xff {
		genre = strconv.Itoa(int(tag[127]))
	}
	var out [][2]string
	for _, field := range [][2]string{
		{"title", text(tag[3:33])}, {"artist", text(tag[33:63])},
		{"album", text(tag[63:93])}, {"year", text(tag[93:97])},
		{"comment", text(comment)}, {"track", track}, {"genre", genre},
	} {
		if field[1] != "" {
			out = append(out, [2]string{"ID3v1 " + field[0], field[1]})
		}
	}
	return out
}

// named collects values by name, so that each name is listed once.
type named map[string][]string

func (n named) add(name string, values ...string) {
	n[name] = append(n[name], values...)
}

func (n named) extra() []core.Extra {
	var out []core.Extra
	for _, name := range slices.Sorted(maps.Keys(n)) {
		out = append(out, core.Extra{Name: name, Value: textOrList(n[name])})
	}
	return out
}

// readMP3 reads an MP3's tags through TagLib, and lists what else the file
// holds that writing would remove.
func readMP3(path string) (core.FileData, error) {
	file, err := readMP3File(path)
	if err != nil {
		return core.FileData{}, err
	}
	// Writing would fail, so say so before anything is approved.
	if _, err := file.pictures(); err != nil {
		return core.FileData{}, err
	}
	tags := map[string][]string{}
	// Without frames in front, TagLib would give those of another tag.
	if file.leading > 0 && len(file.id3v2[0].frames) > 0 {
		if tags, err = taglib.ReadTags(path); err != nil {
			return core.FileData{}, fmt.Errorf("reading tags: %w", err)
		}
	}
	other := unread(file.id3v2, tags)
	for _, item := range file.ape {
		other.add("APE "+item.key, item.value)
	}
	for _, name := range file.others {
		other.add(name, dataValue)
	}
	for _, tag := range file.id3v1 {
		for _, field := range id3v1Extra(tag) {
			other.add(field[0], field[1])
		}
	}
	fields, extra := split(tags, schema)
	properties, err := taglib.ReadProperties(path)
	if err != nil {
		return core.FileData{}, fmt.Errorf("reading its length: %w", err)
	}
	return core.FileData{Fields: fields, Extra: append(extra, other.extra()...),
		HashType: core.HashSlow, Length: properties.Length}, nil
}

// comments says which comment and lyrics frames there are several of.
type commentCount struct {
	byID, byName map[string]int
}

func countComments(id3 []id3Tag) commentCount {
	out := commentCount{map[string]int{}, map[string]int{}}
	for _, tag := range id3 {
		for _, frame := range tag.frames {
			if frame.id != "COMM" && frame.id != "USLT" {
				continue
			}
			_, name, _, _ := frame.decode()
			out.byID[frame.id]++
			out.byName[name]++
		}
	}
	return out
}

// language returns a frame's language, as in " (deu)", if the file has several
// such frames.
func (c commentCount) language(frame id3Frame) string {
	if c.byID[frame.id] < 2 || len(frame.body) < 4 {
		return ""
	}
	return " (" + latin1(frame.body[1:4]) + ")"
}

// isFieldTag says whether a tag holds a field, so that it isn't dropped.
func isFieldTag(name string) bool {
	return slices.ContainsFunc(tagFields, func(field tagField) bool {
		return slices.Contains(field.spellings, name)
	})
}

// unread lists what the frames hold that isn't among the tags that were read,
// apart from pictures. Comments that need their language to be told apart are
// listed with it, and then taken out of tags.
func unread(id3 []id3Tag, tags map[string][]string) named {
	left := map[string][]string{}
	for name, values := range tags {
		left[strings.ToUpper(name)] = slices.Clone(values)
	}
	take := func(name, value string) bool {
		i := slices.Index(left[name], value)
		if i >= 0 {
			left[name] = slices.Delete(left[name], i, i+1)
		}
		return i >= 0
	}

	out := named{}
	several := countComments(id3)
	for _, tag := range id3 {
		// TagLib makes ID3v2.3's year and day into one date.
		date := ""
		if tag.version == 3 {
			date = oldDate(tag.frames)
		}
		merged := date != "" && take("DATE", date)
		for _, frame := range tag.frames {
			if frame.id == "APIC" ||
				merged && (frame.id == "TYER" || frame.id == "TDAT") {
				continue
			}
			label, name, values, ok := frame.decode()
			if !ok {
				out.add(label, dataValue)
				continue
			}
			language := several.language(frame)
			// A comment that is dropped, or one of those that make up a field.
			listed := language != "" &&
				(!isFieldTag(name) || several.byName[name] > 1)
			label += language
			// An empty value that TagLib has a name for is listed by that.
			if frame.id == "TXXX" && len(values) == 0 {
				_, description, _ := strings.Cut(label, " ")
				if !take(name, "") && description != "" {
					out.add(label, description)
				}
			}
			for _, value := range values {
				taken := take(name, value)
				// Old genres are numbers, which TagLib names.
				if !taken && frame.id == "TCON" && isGenreNumber(value) &&
					len(left[name]) > 0 {
					taken = take(name, left[name][0])
				}
				if !taken || listed {
					out.add(label, value)
				}
				if taken && listed && !isFieldTag(name) {
					remove(tags, name, value)
				}
			}
		}
	}
	return out
}

// remove takes a value out of the tags of a name, whatever its letter case.
func remove(tags map[string][]string, name, value string) {
	for key, values := range tags {
		if strings.ToUpper(key) != name {
			continue
		}
		if i := slices.Index(values, value); i >= 0 {
			tags[key] = slices.Delete(slices.Clone(values), i, i+1)
			if len(tags[key]) == 0 {
				delete(tags, key)
			}
		}
	}
}

func oldDate(frames []id3Frame) string {
	var year, day string
	for _, frame := range frames {
		_, _, values, ok := frame.decode()
		switch {
		case !ok || len(values) != 1:
		case frame.id == "TYER":
			year = values[0]
		case frame.id == "TDAT":
			day = values[0]
		}
	}
	if len(year) != 4 || len(day) != 4 {
		return ""
	}
	// The day comes before the month.
	return year + "-" + day[2:] + "-" + day[:2]
}

// isGenreNumber says whether a genre starts with a number of the ID3v1 list.
func isGenreNumber(value string) bool {
	value = strings.TrimPrefix(value, "(")
	end := strings.IndexFunc(value, func(r rune) bool {
		return r < '0' || r > '9'
	})
	return end != 0 && value != "" && (end < 0 || value[end] == ')')
}

// hashMP3 returns the MD5 of the audio frames.
func hashMP3(path string) (core.ContentHash, error) {
	file, err := readMP3File(path)
	if err != nil {
		return "", err
	}
	sum := md5.Sum(file.audio)
	return core.ContentHash(fmt.Sprintf("mpeg-md5:%x", sum)), nil
}

// pictures returns the pictures as the bodies of ID3v2.4 frames, which hold
// the type, MIME type, description, and image.
func (f mp3File) pictures() ([][]byte, error) {
	var out [][]byte
	for _, tag := range f.id3v2 {
		for _, frame := range tag.frames {
			if frame.id != "APIC" {
				continue
			}
			body := frame.body
			ok := !frame.opaque
			if ok && tag.version == 2 {
				body, ok = modernPicture(body)
			}
			if !ok {
				return nil, errors.New("it has a picture that can't be kept")
			}
			out = append(out, body)
		}
	}
	return out, nil
}

// modernPicture changes the format of an ID3v2.2 picture to a MIME type.
func modernPicture(body []byte) ([]byte, bool) {
	if len(body) < 4 {
		return nil, false
	}
	var mime string
	switch strings.ToUpper(string(body[1:4])) {
	case "JPG":
		mime = "image/jpeg"
	case "PNG":
		mime = "image/png"
	default:
		return nil, false
	}
	out := append([]byte{body[0]}, mime...)
	return append(append(out, 0), body[4:]...), true
}

// writeMP3 makes a file hold only its audio, these tags, and its pictures.
func writeMP3(path string, tags map[string][]string) error {
	original, err := readMP3File(path)
	if err != nil {
		return err
	}
	pictures, err := original.pictures()
	if err != nil {
		return err
	}
	// TagLib leaves what it doesn't know, so it only gets the audio.
	if err := os.WriteFile(path, original.audio, 0o600); err != nil {
		return err
	}
	if err := taglib.WriteTags(path, tags, taglib.Clear); err != nil {
		return fmt.Errorf("writing tags: %w", err)
	}

	// TagLib also adds an ID3v1 tag, so only its frames are taken.
	written, err := readMP3File(path)
	if err != nil {
		return err
	}
	if written.leading != 1 || written.id3v2[0].version != 4 {
		return errors.New("its tags weren't written")
	}
	var frames []byte
	for _, frame := range written.id3v2[0].frames {
		frames = append(frames, frame.raw...)
	}
	for _, body := range pictures {
		frames = append(frames, "APIC"...)
		frames = appendSyncsafe(frames, len(body))
		frames = append(append(frames, 0, 0), body...)
	}
	if len(frames) >= 1<<28 {
		return errors.New("its tags are too large")
	}
	out := appendSyncsafe([]byte("ID3\x04\x00\x00"), len(frames))
	out = append(append(out, frames...), original.audio...)
	if err := os.WriteFile(path, out, 0o600); err != nil {
		return err
	}
	return checkMP3(path, original.audio, pictures)
}

// checkMP3 reads a written file back, and compares the audio and pictures.
func checkMP3(path string, audio []byte, pictures [][]byte) error {
	written, err := readMP3File(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(written.audio, audio) {
		return errors.New("writing tags changed the audio")
	}
	kept, err := written.pictures()
	if err != nil {
		return err
	}
	if !slices.EqualFunc(kept, pictures, bytes.Equal) {
		return errors.New("writing tags changed a picture")
	}
	if len(written.id3v2) != 1 || len(written.ape)+len(written.id3v1)+len(written.others) > 0 {
		return errors.New("writing tags left other tags")
	}
	return nil
}
