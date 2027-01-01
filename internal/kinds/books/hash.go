package books

import (
	"bytes"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/belak/jeeves/internal/core"
)

// hash is that of the text of the chapters in reading order, without white
// space. A book that has none uses all of its images.
func (b *book) hash() (core.ContentHash, error) {
	if err := b.checkOpen(); err != nil {
		return "", err
	}
	text := sha256.New()
	size := 0
	for _, id := range b.document.spine {
		i := slices.IndexFunc(b.document.items, func(item manifestItem) bool {
			return item.id == id
		})
		if i < 0 {
			return "", fmt.Errorf("the reading order has an unknown item: %s", id)
		}
		item := b.document.items[i]
		if isImage(item) && item.mediaType != "image/svg+xml" {
			continue
		}
		name := b.resolve(item.href)
		data, err := b.read(name)
		if err != nil {
			return "", err
		}
		n, err := writeText(text, data)
		if err != nil {
			return "", fmt.Errorf("%s: isn't readable as text, so the "+
				"book is damaged or protected: %w", name, err)
		}
		size += n
	}
	if size == 0 {
		images, err := b.images()
		if err != nil {
			return "", err
		}
		if len(images) == 0 {
			return "", errors.New("has no text or images")
		}
		for _, sum := range images {
			text.Write(sum)
		}
	}
	return core.ContentHash(
		fmt.Sprintf("epub-text-sha256:%x", text.Sum(nil))), nil
}

func isImage(item manifestItem) bool {
	return strings.HasPrefix(item.mediaType, "image/")
}

// resolve is where a link of the package document leads in the archive.
func (b *book) resolve(href string) string {
	return resolve(b.path, href)
}

// resolve is where a link in the file from leads, without its fragment.
func resolve(from, href string) string {
	href, _, _ = strings.Cut(href, "#")
	if plain, err := url.PathUnescape(href); err == nil {
		href = plain
	}
	return path.Join(path.Dir(from), href)
}

// writeText writes what a chapter says, without white space, and returns how
// much that is.
func writeText(out io.Writer, chapter []byte) (int, error) {
	decoder := newDecoder(chapter)
	size := 0
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return size, nil
		}
		if err != nil {
			return 0, err
		}
		switch t := token.(type) {
		case xml.StartElement:
			if slices.Contains([]string{"head", "script", "style"}, t.Name.Local) {
				if err := decoder.Skip(); err != nil {
					return 0, err
				}
			}
		case xml.CharData:
			text := bytes.Join(bytes.FieldsFunc(t, unicode.IsSpace), nil)
			size += len(text)
			if _, err := out.Write(text); err != nil {
				return 0, err
			}
		}
	}
}

// images returns the checksums of a book's images, sorted.
func (b *book) images() ([][]byte, error) {
	var out [][]byte
	for _, item := range b.document.items {
		if !isImage(item) {
			continue
		}
		name := b.resolve(item.href)
		file, err := b.open(name)
		if err != nil {
			return nil, err
		}
		sum := sha256.New()
		_, err = io.Copy(sum, file)
		_ = file.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out = append(out, sum.Sum(nil))
	}
	slices.SortFunc(out, bytes.Compare)
	return out, nil
}

// fingerprint covers all of a book but the metadata that can be rewritten. It
// uses the archive's checksums, so only the package document is read.
func (b *book) fingerprint() string {
	var parts []string
	for _, file := range b.archive.File {
		if file.Name != b.path && !strings.HasSuffix(file.Name, "/") {
			parts = append(parts, fmt.Sprintf("file %q %08x %d",
				file.Name, file.CRC32, file.UncompressedSize64))
		}
	}
	for _, element := range b.document.metadata {
		if changesDisplay(element) {
			parts = append(parts, fmt.Sprintf("meta %q %q %q", metaName(element),
				element.attr("refines"), metaValue(element)))
		}
	}
	slices.Sort(parts)
	sum := sha256.New()
	fmt.Fprintf(sum, "%q %x\n%s", b.path, b.document.rest,
		strings.Join(parts, "\n"))
	return fmt.Sprintf("%x", sum.Sum(nil))
}
