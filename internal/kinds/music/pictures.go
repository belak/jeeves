package music

// The pictures that files hold, and which of them stay when one is written.

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mewkiz/flac/meta"
	"go.senan.xyz/taglib"

	"github.com/belak/jeeves/internal/core"
	"github.com/belak/jeeves/internal/picture"
)

const (
	frontCover   = "Front Cover"
	otherPicture = "Other"
)

// pictureTypes are TagLib's names for the types that FLAC and ID3v2 number.
var pictureTypes = []string{
	otherPicture, "File Icon", "Other File Icon", frontCover, "Back Cover",
	"Leaflet Page", "Media", "Lead Artist", "Artist", "Conductor", "Band",
	"Composer", "Lyricist", "Recording Location", "During Recording",
	"During Performance", "Movie Screen Capture", "Coloured Fish",
	"Illustration", "Band Logo", "Publisher Logo",
}

// embeddedPicture is a picture in a file.
type embeddedPicture struct {
	desc taglib.ImageDesc
	data []byte
	// Where a FLAC holds it: the number of its block, or the name of the
	// comment.
	block   int
	comment string
}

const extraFront = "extra front cover"

// name is what a review calls a picture that isn't the front cover.
func (p embeddedPicture) name() string {
	var name string
	switch p.desc.Type {
	case frontCover:
		name = extraFront
	case "Back Cover":
		name = "back cover"
	case otherPicture, "":
		name = "picture"
	default:
		name = strings.ToLower(p.desc.Type) + " picture"
	}
	if p.desc.Description != "" {
		name += ` "` + p.desc.Description + `"`
	}
	return name
}

func described(data []byte) core.Data {
	return core.NewData(data, picture.Describe(data))
}

// frontIndex is that of the picture that counts as the front cover, or -1.
func frontIndex(pictures []embeddedPicture) int {
	return slices.IndexFunc(pictures, func(p embeddedPicture) bool {
		return p.desc.Type == frontCover
	})
}

// addPictures sorts a file's pictures into the cover field and the others.
func addPictures(data *core.FileData, pictures []embeddedPicture) {
	front := frontIndex(pictures)
	for i, p := range pictures {
		if i == front {
			data.Fields[coverField] = described(p.data)
		} else {
			data.Extra = append(data.Extra,
				core.Extra{Name: p.name(), Value: described(p.data)})
		}
	}
}

// readPictures returns the pictures that a file holds.
func readPictures(path string) ([]embeddedPicture, error) {
	switch extension(path) {
	case ".flac":
		head, err := readHeader(path)
		return head.pictures, err
	case ".mp3":
		file, err := readMP3File(path)
		if err != nil {
			return nil, err
		}
		return mp3Pictures(path, file)
	}
	properties, err := taglib.ReadProperties(path)
	if err != nil {
		return nil, fmt.Errorf("reading its pictures: %w", err)
	}
	out := make([]embeddedPicture, len(properties.Images))
	for i, desc := range properties.Images {
		data, err := taglib.ReadImageOptions(path, i)
		if err != nil {
			return nil, fmt.Errorf("reading its pictures: %w", err)
		}
		out[i] = embeddedPicture{desc: desc, data: data}
	}
	return out, nil
}

// readEmbedded returns the content of the picture with this hash.
func readEmbedded(path string, hash core.ContentHash) ([]byte, error) {
	pictures, err := readPictures(path)
	if err != nil {
		return nil, err
	}
	for _, p := range pictures {
		if core.NewData(p.data, "").Hash == hash {
			return p.data, nil
		}
	}
	return nil, &core.ChangedError{Path: path}
}

// commentPicture reads a picture that a FLAC keeps in its comments. One that
// can't be decoded is still a picture.
func commentPicture(name, value string) embeddedPicture {
	out := embeddedPicture{
		desc:    taglib.ImageDesc{Type: otherPicture},
		data:    []byte(value),
		comment: name,
	}
	data, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return out
	}
	out.data = data
	if name != "METADATA_BLOCK_PICTURE" || len(data) >= 1<<24 {
		return out
	}
	// It is the body of a picture block, so give it a header.
	size := len(data)
	header := []byte{0x86, byte(size >> 16), byte(size >> 8), byte(size)}
	block, err := meta.Parse(bytes.NewReader(append(header, data...)))
	if err != nil {
		return out
	}
	found := block.Body.(*meta.Picture)
	out.desc, out.data = flacDesc(found), found.Data
	return out
}

func flacDesc(p *meta.Picture) taglib.ImageDesc {
	kind := otherPicture
	if int(p.Type) < len(pictureTypes) {
		kind = pictureTypes[p.Type]
	}
	return taglib.ImageDesc{
		Type: kind, Description: p.Desc, MIMEType: p.MIME}
}

// arrange says which of a file's pictures stay when it gets these fields and
// keeps extra, and returns the cover to add, if the right one isn't there. A
// front cover that is right stays as it is.
func arrange(
	old []embeddedPicture, fields core.Fields, extra []core.Extra,
	content core.Content,
) (stay []bool, added []byte, err error) {
	want, wanted := fields[coverField].(core.Data)
	front, found := frontIndex(old), false
	left := slices.Clone(extra)
	stay = make([]bool, len(old))
	for i, p := range old {
		hash := core.NewData(p.data, "").Hash
		if i == front {
			found = wanted && hash == want.Hash
			stay[i] = found
			continue
		}
		at := slices.IndexFunc(left, func(e core.Extra) bool {
			data, ok := e.Value.(core.Data)
			return ok && e.Name == p.name() && data.Hash == hash
		})
		if at >= 0 {
			stay[i], left = true, slices.Delete(left, at, at+1)
		}
	}
	// The values of one comment stay or go together.
	gone := map[string]bool{}
	for i, p := range old {
		if !stay[i] && p.comment != "" {
			gone[p.comment] = true
		}
	}
	for i, p := range old {
		if gone[p.comment] {
			stay[i], found = false, found && i != front
		}
	}
	if !wanted || found {
		return stay, nil, nil
	}
	if content == nil {
		return nil, nil, errors.New("the cover's content is missing")
	}
	added, err = content(want)
	return stay, added, err
}

// importCover adds a front cover to a FLAC.
func importCover(path string, data []byte) error {
	// metaflac splits what it is given at "|", which a folder's name may
	// hold, so it runs in the folder and is given the file's name alone.
	file, err := os.CreateTemp(filepath.Dir(path), "cover-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, err = file.Write(data)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	cmd := exec.Command("metaflac", "--import-picture-from=3|image/jpeg|||"+
		filepath.Base(file.Name()), "--", filepath.Base(path))
	cmd.Dir = filepath.Dir(path)
	return run(cmd, nil)
}
