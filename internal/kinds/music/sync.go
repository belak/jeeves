package music

// What music adds to synced libraries: MP3s, and covers for simple players.

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"

	"go.senan.xyz/taglib"

	"github.com/belak/jeeves/internal/core"
	"github.com/belak/jeeves/internal/picture"
)

var (
	_ core.Syncer         = Kind{}
	_ core.SyncConversion = target{}
	_ core.ContentReader  = Kind{}
)

const (
	coverSize = "cover_size"
	coverFile = "cover_file"
	// playerSide is the longest side of a cover for a player, unless
	// cover_size says otherwise.
	playerSide = 500
	coverName  = "cover.jpg"
)

// SyncFormats lists LAME's VBR qualities, from best to smallest.
func (Kind) SyncFormats() []string {
	out := make([]string, 10)
	for i := range out {
		out[i] = "mp3-v" + strconv.Itoa(i)
	}
	return out
}

// SyncSettings are about covers.
func (Kind) SyncSettings() []core.SyncSetting {
	return []core.SyncSetting{
		{Name: coverSize, Example: "500", Help: "the most pixels for covers, " +
			"and the default with convert"},
		{Name: coverFile, Example: "true",
			Help: "also writes a cover.jpg of that size at most"},
	}
}

type target struct {
	quality string // LAME's -V, or "" if files are copied
	// side is the longest side of an embedded cover, or 0 to leave it.
	side int
	file bool // whether a cover.jpg is written
}

// Syncing checks the settings of a synced library.
func (k Kind) Syncing(
	convert string, settings map[string]any,
) (core.Target, error) {
	var out target
	if convert != "" {
		if !slices.Contains(k.SyncFormats(), convert) {
			return core.Target{}, fmt.Errorf("convert must be one of: %s",
				strings.Join(k.SyncFormats(), ", "))
		}
		out.quality = strings.TrimPrefix(convert, "mp3-v")
		out.side = playerSide
	}
	for name, value := range settings {
		switch name {
		case coverSize:
			n, ok := value.(int64)
			if !ok || n < 1 || n > 1<<16 {
				return core.Target{}, errors.New("[sync] cover_size must be a number " +
					"of pixels")
			}
			out.side = int(n)
		case coverFile:
			on, ok := value.(bool)
			if !ok {
				return core.Target{}, errors.New("[sync] cover_file must be true or false")
			}
			out.file = on
		default:
			return core.Target{}, fmt.Errorf("[sync] unknown key: %s", name)
		}
	}
	result := core.Target{Write: out.Write}
	if out.quality != "" {
		result.Conversion = out
	}
	if out.side != 0 || out.file {
		result.Adapt = out.Adapt
	}
	return result, nil
}

// Extension says that FLACs become MP3s with convert.
func (t target) Extension(name string) (string, bool) {
	if t.quality != "" && extension(name) == ".flac" {
		return ".mp3", true
	}
	return extension(name), false
}

// Ready looks for the programs that converting runs.
func (t target) Ready() error {
	if t.quality == "" {
		return nil
	}
	for _, name := range []string{"flac", "lame"} {
		if _, err := exec.LookPath(name); err != nil {
			return fmt.Errorf("converting needs %s: %w", name, err)
		}
	}
	return nil
}

// Adapt makes covers as small as the settings ask, and adds cover.jpg.
func (t target) Adapt(
	item *core.Item, content core.Content, notes core.Notes,
) ([]core.NewFile, core.Content, error) {
	c := &scaler{content: content, notes: notes,
		made: map[core.ContentHash]func() ([]byte, error){}}

	var added []core.NewFile
	if t.file {
		// The one of the album, not one of single tracks.
		if cover, ok := item.Fields[coverField].(core.Data); ok {
			side := t.side
			if side == 0 {
				side = playerSide
			}
			small, err := c.scale(cover, side)
			if err != nil {
				return nil, nil, err
			}
			added = append(added, core.NewFile{Name: coverName, Data: small})
		}
	}
	if t.side > 0 {
		all := []core.Fields{item.Fields}
		for _, file := range item.Files {
			all = append(all, file.Fields)
		}
		for _, fields := range all {
			cover, ok := fields[coverField].(core.Data)
			if !ok {
				continue
			}
			small, err := c.scale(cover, t.side)
			if err != nil {
				return nil, nil, err
			}
			fields[coverField] = small
		}
	}
	return added, c.serve, nil
}

// scaler makes covers smaller, only once it is needed.
type scaler struct {
	content core.Content
	notes   core.Notes
	made    map[core.ContentHash]func() ([]byte, error)
}

func (c *scaler) serve(data core.Data) ([]byte, error) {
	if get, ok := c.made[data.Hash]; ok {
		return get()
	}
	return c.content(data)
}

// scale returns a baseline JPEG of a cover with no side over side, which is
// the cover itself if it is one already. One that can't be decoded stays.
func (c *scaler) scale(cover core.Data, side int) (core.Data, error) {
	key := fmt.Sprintf("synced cover %s %d %d %s",
		picture.Version, side, maxPicture, cover.Hash)
	encode := sync.OnceValues(func() ([]byte, error) {
		data, err := c.content(cover)
		if err != nil {
			return nil, err
		}
		return picture.Baseline(data, side, maxPicture)
	})
	if note, ok := c.notes.Recall(key); ok && note != "" {
		hash, label, _ := strings.Cut(note, " ")
		known := core.Data{Hash: core.ContentHash(hash), Label: label}
		if known.Hash == cover.Hash {
			return cover, nil
		}
		c.made[known.Hash] = encode
		return known, nil
	}
	data, err := c.content(cover)
	if err != nil {
		return core.Data{}, err
	}
	small, err := picture.Baseline(data, side, maxPicture)
	if err != nil {
		return cover, nil //nolint:nilerr // It stays as it is.
	}
	out := described(small)
	c.notes.Note(key, string(out.Hash)+" "+out.Label)
	if out.Hash == cover.Hash {
		return cover, nil
	}
	c.made[out.Hash] = func() ([]byte, error) { return small, nil }
	return out, nil
}

// Content reads a picture of a file.
func (Kind) Content(path string, data core.Data) ([]byte, error) {
	return readEmbedded(path, data.Hash)
}

// Write writes the tags and pictures of a file that is made from source, with
// the totals of track and disc in their numbers, since players look there.
func (target) Write(
	path, source string, fields core.Fields, extra []core.Extra,
	content core.Content,
) error {
	tags, err := tagsFor(fields)
	if err != nil {
		return err
	}
	switch extension(path) {
	case ".flac":
		return writeFLAC(path, tags, fields, extra, content)
	case ".mp3":
		// A converted file doesn't have the pictures of its source yet.
		if extension(source) == ".flac" {
			if err := carryToMP3(source, path); err != nil {
				return err
			}
		}
		foldTotals(tags)
		return writeMP3(path, tags, fields, extra, content)
	}
	return errors.New("not a FLAC or MP3 file")
}

// carryToMP3 adds the pictures of a FLAC to an MP3, from which writeMP3 keeps
// those that stay.
func carryToMP3(from, to string) error {
	pictures, err := readPictures(from)
	if err != nil {
		return err
	}
	for i, p := range pictures {
		mime := p.desc.MIMEType
		err := taglib.WriteImageOptions(
			to, p.data, i, p.desc.Type, p.desc.Description, mime)
		if err != nil {
			return fmt.Errorf("writing a picture: %w", err)
		}
	}
	return nil
}

// foldTotals puts the totals of track and disc in their numbers.
func foldTotals(tags map[string][]string) {
	for _, pair := range [][2]string{
		{"number", "disc_tracks"}, {"disc", "discs"},
	} {
		number, total := spellings(pair[0])[0], spellings(pair[1])[0]
		if len(tags[number]) != 1 || len(tags[total]) != 1 {
			continue
		}
		tags[number] = []string{tags[number][0] + "/" + tags[total][0]}
		delete(tags, total)
	}
}
