package music

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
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
	id3v2 [][]byte
	front int // how many of them are in front
	audio []byte
	tags  []string // the names of other tags at the end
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
	var err error
	out.id3v2, data, err = cutID3v2(data)
	if err != nil {
		return out, err
	}
	out.front = len(out.id3v2)
	for {
		start, name, err := cutEndTag(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return out, err
		}
		if name != "" {
			data, out.tags = data[:start], append(out.tags, name)
			continue
		}
		// An ID3v2 tag at the end has a footer, which repeats its header.
		footer := len(data) - 10
		if footer < 0 || string(data[footer:footer+3]) != "3DI" {
			break
		}
		header := append([]byte("ID3"), data[footer+3:]...)
		at := len(data) - int(id3v2Size(header))
		if at < 0 || !bytes.HasPrefix(data[at:], []byte("ID3")) ||
			id3v2Size(data[at:]) != int64(len(data)-at) {
			return out, errors.New("a tag at the end is damaged")
		}
		out.id3v2 = slices.Insert(out.id3v2, out.front, data[at:])
		data = data[:at]
	}
	if len(data) < 2 || data[0] != 0xff || data[1]&0xe0 != 0xe0 {
		return out, noAudio(data, out.front > 0)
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

// cutEndTag looks for an ID3v1, APE, or Lyrics3 tag at the end of the first
// end bytes of a file, and returns where it starts and its name.
func cutEndTag(file io.ReaderAt, end int64) (int64, string, error) {
	switch {
	case holds(file, end-128, "TAG"):
		return end - 128, "ID3v1 tag", nil
	case holds(file, end-32, "APETAGEX"):
		start, err := apeStart(file, end)
		return start, "APE tag", err
	case holds(file, end-227, "TAG+"):
		return end - 227, "TAG+ tag", nil
	case holds(file, end-9, "LYRICS200"):
		// Six digits give the size of what is before them.
		var digits [6]byte
		if _, err := file.ReadAt(digits[:], end-15); err == nil {
			size, err := strconv.Atoi(string(digits[:]))
			start := end - 15 - int64(size)
			if err == nil && size > 0 && holds(file, start, "LYRICSBEGIN") {
				return start, "Lyrics3 tag", nil
			}
		}
		return end, "", errors.New("its Lyrics3 tag is damaged")
	}
	return end, "", nil
}

// holds says whether a file has this text at an offset.
func holds(file io.ReaderAt, at int64, text string) bool {
	found := make([]byte, len(text))
	_, err := file.ReadAt(found, max(at, 0))
	return at >= 0 && err == nil && string(found) == text
}

// apeStart returns where the APE tag starts whose footer ends at end.
func apeStart(file io.ReaderAt, end int64) (int64, error) {
	damaged := errors.New("its APE tag is damaged")
	le := binary.LittleEndian
	var footer [32]byte
	if _, err := file.ReadAt(footer[:], end-32); err != nil {
		return end, err
	}
	// The size counts the items and the footer, but not the header.
	size := int64(le.Uint32(footer[12:]))
	header := le.Uint32(footer[20:])&(1<<31) != 0
	start := end - size
	if header {
		start -= 32
	}
	if size < 32 || start < 0 || header && !holds(file, start, "APETAGEX") {
		return end, damaged
	}
	// The items have to fill the size, or the footer may claim some audio.
	items := make([]byte, size-32)
	if _, err := file.ReadAt(items, end-size); err != nil {
		return end, err
	}
	for range le.Uint32(footer[16:]) {
		if len(items) < 8 {
			return end, damaged
		}
		length := int(le.Uint32(items))
		_, value, ok := bytes.Cut(items[8:], []byte{0})
		if !ok || length < 0 || length > len(value) {
			return end, damaged
		}
		items = value[length:]
	}
	if len(items) != 0 {
		return end, damaged
	}
	return start, nil
}

// dataValue stands for content that can't be shown as text.
const dataValue = "(data)"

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
	properties, err := taglib.ReadProperties(path)
	if err != nil {
		return core.FileData{}, fmt.Errorf("reading its length: %w", err)
	}
	tags := map[string][]string{}
	// Without a tag in front, TagLib would give those of another one.
	if file.front > 0 {
		if tags, err = taglib.ReadTags(path); err != nil {
			return core.FileData{}, fmt.Errorf("reading tags: %w", err)
		}
	}
	// Writing would fail, so say so before anything is approved.
	pictures, err := keptPictures(path, file, properties.Images)
	if err != nil {
		return core.FileData{}, err
	}
	other := named{}
	for _, name := range file.tags {
		other[name] = []string{dataValue}
	}
	// TagLib only reads the first tag in front, and not one with an ID3v2.3
	// extended header.
	unread := len(tags)+len(properties.Images) == 0 &&
		slices.ContainsFunc(file.id3v2, func(tag []byte) bool {
			return len(bytes.Trim(tag[10:], "\x00")) > 0
		})
	if unread || len(file.id3v2) > 1 {
		other["ID3v2 tag"] = []string{dataValue}
	}
	fields, extra := split(tags, schema)
	data := core.FileData{Fields: fields, Extra: append(extra, other.extra()...),
		HashType: core.HashSlow, Length: properties.Length}
	addPictures(&data, pictures)
	return data, nil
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

func samePicture(a, b embeddedPicture) bool {
	return a.desc == b.desc && bytes.Equal(a.data, b.data)
}

// mp3Pictures returns the pictures of the tag in front.
func mp3Pictures(path string, file mp3File) ([]embeddedPicture, error) {
	properties, err := taglib.ReadProperties(path)
	if err != nil {
		return nil, fmt.Errorf("reading its pictures: %w", err)
	}
	return keptPictures(path, file, properties.Images)
}

// keptPictures returns the pictures that TagLib sees, and refuses a file whose
// pictures TagLib, which copies them, can't keep as they are.
func keptPictures(
	path string, file mp3File, images []taglib.ImageDesc,
) ([]embeddedPicture, error) {
	cantKeep := errors.New("it has a picture that can't be kept")
	inATag := func(data []byte) bool {
		return slices.ContainsFunc(file.id3v2, func(tag []byte) bool {
			return bytes.Contains(tag, data)
		})
	}
	if file.front == 0 {
		return nil, nil
	}
	out := make([]embeddedPicture, len(images))
	for i, desc := range images {
		data, err := taglib.ReadImageOptions(path, i)
		if err != nil {
			return nil, fmt.Errorf("reading its pictures: %w", err)
		}
		// TagLib would change the bytes of one whose tag wrongly says that
		// it is unsynchronized.
		if len(data) == 0 || !inATag(data) {
			return nil, cantKeep
		}
		out[i] = embeddedPicture{desc: desc, data: data}
	}
	return out, nil
}

// writeMP3 makes a file hold only its audio, these tags, and the pictures that
// stay.
func writeMP3(
	path string, tags map[string][]string, fields core.Fields,
	extra []core.Extra, content core.Content,
) error {
	original, err := readMP3File(path)
	if err != nil {
		return err
	}
	old, err := mp3Pictures(path, original)
	if err != nil {
		return err
	}
	stay, cover, err := arrange(old, fields, extra, content)
	if err != nil {
		return err
	}
	var pictures []embeddedPicture
	if cover != nil {
		pictures = append(pictures, embeddedPicture{desc: taglib.ImageDesc{
			Type: frontCover, MIMEType: "image/jpeg"}, data: cover})
	}
	for i, p := range old {
		if stay[i] {
			pictures = append(pictures, p)
		}
	}
	// TagLib leaves what it doesn't know, so it only gets the audio.
	if err := os.WriteFile(path, original.audio, 0o600); err != nil {
		return err
	}
	given, number := zeroNumber(tags)
	if err := taglib.WriteTags(path, given, taglib.Clear); err != nil {
		return fmt.Errorf("writing tags: %w", err)
	}
	for i, p := range pictures {
		if err := taglib.WriteImageOptions(path, p.data, i,
			p.desc.Type, p.desc.Description, p.desc.MIMEType); err != nil {
			return fmt.Errorf("writing a picture: %w", err)
		}
	}

	// TagLib also adds an ID3v1 tag, so only the tag in front is kept.
	written, err := readMP3File(path)
	if err != nil {
		return err
	}
	if written.front != 1 || written.id3v2[0][3] != 4 {
		return errors.New("its tags weren't written")
	}
	if number != "" {
		if err := restoreZero(written.id3v2[0], number); err != nil {
			return err
		}
	}
	out := slices.Concat(written.id3v2[0], original.audio)
	if err := os.WriteFile(path, out, 0o600); err != nil {
		return err
	}
	return checkMP3(path, original.audio, pictures)
}

// zeroNumber works around TagLib not writing a track number that starts with
// 0, as that of a hidden track does. It returns tags with a 1 there instead,
// and the number that was replaced, if any.
func zeroNumber(tags map[string][]string) (map[string][]string, string) {
	values := tags["TRACKNUMBER"]
	if len(values) != 1 || !strings.HasPrefix(values[0], "0") {
		return tags, ""
	}
	out := maps.Clone(tags)
	out["TRACKNUMBER"] = []string{"1" + values[0][1:]}
	return out, "1" + values[0][1:]
}

// restoreZero puts the 0 back in the frame that TagLib wrote with number.
func restoreZero(tag []byte, number string) error {
	// The name, size, flags, and UTF-8 of an ID3v2.4 text frame.
	frame := append([]byte{'T', 'R', 'C', 'K',
		0, 0, 0, byte(len(number) + 1), 0, 0, 3}, number...)
	at := bytes.Index(tag, frame)
	if at < 0 || bytes.Count(tag, frame) != 1 {
		return errors.New("its track number wasn't written")
	}
	tag[at+len(frame)-len(number)] = '0'
	return nil
}

// checkMP3 reads a written file back, and compares the audio and pictures.
func checkMP3(path string, audio []byte, pictures []embeddedPicture) error {
	written, err := readMP3File(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(written.audio, audio) {
		return errors.New("writing tags changed the audio")
	}
	kept, err := mp3Pictures(path, written)
	if err != nil {
		return err
	}
	if !slices.EqualFunc(kept, pictures, samePicture) {
		return errors.New("writing tags changed a picture")
	}
	if len(written.id3v2) != 1 || len(written.tags) > 0 {
		return errors.New("writing tags left other tags")
	}
	return nil
}
