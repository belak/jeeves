package books

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"golang.org/x/text/encoding/ianaindex"
)

// maxXMLBytes is the most to read of one XML file, in case an archive is
// malicious.
const maxXMLBytes = 16 << 20

var byteOrderMark = []byte("\ufeff")

// book is an open EPUB.
type book struct {
	archive *zip.ReadCloser
	// path is where the package document is in the archive.
	path     string
	document document
}

func (b *book) close() { _ = b.archive.Close() }

func openEPUB(path string) (*book, error) {
	archive, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	out := &book{archive: archive}
	if err := out.readDocument(); err != nil {
		out.close()
		return nil, err
	}
	return out, nil
}

func (b *book) readDocument() error {
	const container = "META-INF/container.xml"
	data, err := b.read(container)
	if err != nil {
		return err
	}
	decoder := newDecoder(data)
	for b.path == "" {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return errors.New("container.xml names no package document")
		}
		if err != nil {
			return fmt.Errorf("%s: %w", container, err)
		}
		if t, ok := token.(xml.StartElement); ok && t.Name.Local == "rootfile" {
			b.path = attr(t.Attr, "full-path")
		}
	}
	if data, err = b.read(b.path); err != nil {
		return err
	}
	if b.document, err = parseDocument(data); err != nil {
		return fmt.Errorf("%s: %w", b.path, err)
	}
	return nil
}

// open opens a file of the archive.
func (b *book) open(name string) (io.ReadCloser, error) {
	i := slices.IndexFunc(b.archive.File, func(f *zip.File) bool {
		return f.Name == name
	})
	if i < 0 {
		return nil, fmt.Errorf("%s: not found", name)
	}
	file, err := b.archive.File[i].Open()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return file, nil
}

// has says whether the archive has a file.
func (b *book) has(name string) bool {
	return slices.ContainsFunc(b.archive.File, func(f *zip.File) bool {
		return f.Name == name
	})
}

// read reads an XML file of the archive.
func (b *book) read(name string) ([]byte, error) {
	return b.readUpTo(name, maxXMLBytes)
}

// readUpTo reads a file of the archive that has to be smaller than most.
func (b *book) readUpTo(name string, most int64) ([]byte, error) {
	file, err := b.open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, most+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if int64(len(data)) > most {
		return nil, fmt.Errorf("%s: too large", name)
	}
	return data, nil
}

func newDecoder(data []byte) *xml.Decoder {
	data = bytes.TrimPrefix(data, byteOrderMark)
	decoder := xml.NewDecoder(bytes.NewReader(data))
	decoder.CharsetReader = charsetReader
	// Chapters can use these without declaring them.
	decoder.Entity = xml.HTMLEntity
	return decoder
}

// charsetReader decodes a document that declares an encoding other than UTF-8.
func charsetReader(name string, input io.Reader) (io.Reader, error) {
	encoding, err := ianaindex.IANA.Encoding(name)
	if err != nil || encoding == nil {
		return nil, fmt.Errorf("unknown encoding: %q", name)
	}
	return encoding.NewDecoder().Reader(input), nil
}

// attr returns an attribute by its name without its namespace, or "".
func attr(attrs []xml.Attr, name string) string {
	for _, attr := range attrs {
		if attr.Name.Local == name && attr.Name.Space != "xmlns" {
			return attr.Value
		}
	}
	return ""
}

// document is what a package document says.
type document struct {
	version  string
	unique   string // the id of the unique identifier
	metadata []element
	items    []manifestItem
	spine    []string // the ids of items, in reading order
	// rest is a checksum of everything outside the metadata.
	rest [sha256.Size]byte

	// inside is where the content of the metadata starts and ends in the text,
	// and blocks how many elements hold metadata. Only the first one counts.
	inside [2]int
	blocks int
	hasDC  bool // whether dc is declared as Dublin Core's prefix there
}

type manifestItem struct{ id, href, mediaType string }

// element is a child of the metadata, with the text of all that is in it.
type element struct {
	xml.Name
	attrs []xml.Attr
	text  string
	// start and end are where it is in the document.
	start, end int
}

func (e element) attr(name string) string { return attr(e.attrs, name) }

// words is the text with runs of white space collapsed.
func (e element) words() string {
	return strings.Join(strings.Fields(e.text), " ")
}

func parseDocument(data []byte) (document, error) {
	var out document
	rest := sha256.New()
	decoder := newDecoder(data)
	// metadata is the depth of the innermost element that holds metadata, and
	// child that of the one being read, or 0.
	depth, metadata, child := 0, 0, 0
	found := false
	var text strings.Builder
	declare := func(attrs []xml.Attr) {
		for _, a := range attrs {
			if a.Name.Space == "xmlns" && a.Name.Local == "dc" {
				out.hasDC = a.Value == dcSpace
			}
		}
	}
	for {
		start := int(decoder.InputOffset())
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return document{}, err
		}
		switch t := token.(type) {
		case xml.StartElement:
			depth++
			name := t.Name.Local
			switch {
			case depth == 1:
				found = name == "package"
				out.version = attr(t.Attr, "version")
				out.unique = attr(t.Attr, "unique-identifier")
				declare(t.Attr)
			case depth == 2 && name == "metadata":
				metadata = depth
				if out.blocks++; out.blocks == 1 {
					out.inside[0] = int(decoder.InputOffset())
					declare(t.Attr)
				}
				continue
			case child > 0:
				continue
			// Books from before EPUB 2 was settled have these in between.
			case metadata > 0 && (name == "dc-metadata" || name == "x-metadata"):
				metadata = depth
				continue
			case metadata > 0:
				child = depth
				text.Reset()
				out.metadata = append(out.metadata,
					element{Name: t.Name, attrs: slices.Clone(t.Attr), start: start})
				continue
			case name == "item":
				out.items = append(out.items, manifestItem{attr(t.Attr, "id"),
					attr(t.Attr, "href"), attr(t.Attr, "media-type")})
			case name == "itemref":
				out.spine = append(out.spine, attr(t.Attr, "idref"))
			}
			fmt.Fprintf(rest, "<%q %q\n", t.Name.Space, name)
			for _, a := range sortedAttrs(t.Attr) {
				fmt.Fprintf(rest, "%q %q %q\n", a.Name.Space, a.Name.Local, a.Value)
			}
		case xml.EndElement:
			switch {
			case metadata == 0:
				fmt.Fprint(rest, ">\n")
			case depth == child:
				last := &out.metadata[len(out.metadata)-1]
				last.text, last.end = text.String(), int(decoder.InputOffset())
				child = 0
			case depth == metadata && depth > 2:
				metadata--
			case depth == metadata:
				metadata = 0
				if out.blocks == 1 {
					out.inside[1] = start
				}
			}
			depth--
		case xml.CharData:
			if child > 0 {
				text.Write(t)
			} else if words := bytes.Fields(t); metadata == 0 && len(words) > 0 {
				fmt.Fprintf(rest, "%q\n", words)
			}
		}
	}
	if !found {
		return document{}, errors.New("has no package")
	}
	rest.Sum(out.rest[:0])
	return out, nil
}

// sortedAttrs leaves out the declarations of namespaces.
func sortedAttrs(attrs []xml.Attr) []xml.Attr {
	out := slices.DeleteFunc(slices.Clone(attrs), func(a xml.Attr) bool {
		return a.Name.Space == "xmlns" || a.Name.Local == "xmlns"
	})
	slices.SortFunc(out, func(a, b xml.Attr) int {
		return strings.Compare(a.Name.Space+" "+a.Name.Local,
			b.Name.Space+" "+b.Name.Local)
	})
	return out
}
