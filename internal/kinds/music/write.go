package music

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/belak/jeeves/internal/core"
)

// Write replaces a file's tags with these fields, and its pictures with the
// cover among them and those in extra. The audio stays.
func (Kind) Write(
	path string, fields core.Fields, extra []core.Extra, content core.Content,
) error {
	tags, err := tagsFor(fields)
	if err != nil {
		return err
	}
	switch extension(path) {
	case ".flac":
		return writeFLAC(path, tags, fields, extra, content)
	case ".mp3":
		return writeMP3(path, tags, fields, extra, content)
	}
	return errors.New("not a FLAC or MP3 file")
}

// writeFLAC replaces a FLAC's tags and pictures with metaflac. Everything else
// stays, apart from ID3 and APE tags.
func writeFLAC(
	path string, tags map[string][]string, fields core.Fields,
	extra []core.Extra, content core.Content,
) error {
	head, err := readHeader(path)
	if err != nil {
		return err
	}
	stay, cover, err := arrange(head.pictures, fields, extra, content)
	if err != nil {
		return err
	}
	var blocks []string
	removed := []string{}
	for i, p := range head.pictures {
		switch {
		case stay[i]:
		case p.comment != "":
			removed = append(removed, p.comment)
		default:
			blocks = append(blocks, strconv.Itoa(p.block))
		}
	}
	original, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	// metaflac would keep an ID3v2 tag, and flac fails on one at the end.
	if err := os.WriteFile(path, original[head.start:head.end], 0o600); err != nil {
		return err
	}
	if len(blocks) > 0 {
		err = runProgram(nil, nil, "metaflac", "--remove",
			"--block-number="+strings.Join(blocks, ","), "--", path)
		if err != nil {
			return err
		}
	}
	kept := slices.DeleteFunc(slices.Clone(keptComments),
		func(name string) bool { return slices.Contains(removed, name) })
	args := []string{"--no-utf8-convert",
		"--remove-all-tags-except=" + strings.Join(kept, "=")}
	for _, name := range slices.Sorted(maps.Keys(tags)) {
		for _, value := range tags[name] {
			args = append(args, "--set-tag="+name+"="+value)
		}
	}
	err = runProgram(nil, nil, "metaflac", append(args, "--", path)...)
	if err != nil {
		return err
	}
	if cover != nil {
		if err := importCover(path, cover); err != nil {
			return err
		}
	}

	// The audio's hash can't tell, since it is only the one in the header.
	written, err := readHeader(path)
	if err != nil {
		return err
	}
	after, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(after[written.audio:], original[head.audio:head.end]) {
		return errors.New("writing tags changed the audio")
	}
	// The end of the audio can look like a tag, which flac would find.
	if len(head.tags) > 0 {
		return runProgram(nil, nil, "flac", "--test", "--silent", "--", path)
	}
	return nil
}

// tagsFor returns the tags that hold these fields.
func tagsFor(fields core.Fields) (map[string][]string, error) {
	tags := map[string][]string{}
	for _, field := range tagFields {
		var values []string
		switch v := fields[field.name].(type) {
		case nil:
			continue
		case core.Text:
			values = []string{string(v)}
		case core.Int:
			values = []string{strconv.FormatInt(int64(v), 10)}
		case core.Bool:
			values = []string{"1"}
		case core.List:
			values = v
		}
		for _, value := range values {
			// TagLib would cut or split these.
			if strings.ContainsAny(value, "\x00\v") {
				return nil, fmt.Errorf(
					"%s has a character that can't be written", field.name)
			}
		}
		tags[field.spellings[0]] = values
	}
	return tags, nil
}
