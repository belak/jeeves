package books

import (
	"archive/zip"
	"bytes"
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

func readEPUB(path string) (book, error) {
	archive, err := zip.OpenReader(path)
	if err != nil {
		return book{}, err
	}
	defer func() { _ = archive.Close() }()

	container, err := readXML(&archive.Reader, "META-INF/container.xml")
	if err != nil {
		return book{}, err
	}
	// The package document holds the metadata.
	i := slices.IndexFunc(container, func(e element) bool {
		return e.name == "rootfile"
	})
	if i < 0 || container[i].attr("full-path") == "" {
		return book{}, errors.New("container.xml names no package document")
	}
	elements, err := readXML(&archive.Reader, container[i].attr("full-path"))
	if err != nil {
		return book{}, err
	}
	return fromElements(elements), nil
}

func readXML(archive *zip.Reader, name string) ([]element, error) {
	i := slices.IndexFunc(archive.File, func(f *zip.File) bool {
		return f.Name == name
	})
	if i < 0 {
		return nil, fmt.Errorf("%s: not found", name)
	}
	file, err := archive.File[i].Open()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxXMLBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if len(data) > maxXMLBytes {
		return nil, fmt.Errorf("%s: too large", name)
	}
	elements, err := parseElements(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return elements, nil
}

// element is an XML element, with names stripped of their namespace.
type element struct {
	name  string
	attrs []xml.Attr
	text  string
}

func (e element) attr(name string) string {
	for _, attr := range e.attrs {
		if attr.Name.Local == name && attr.Name.Space != "xmlns" {
			return attr.Value
		}
	}
	return ""
}

// words is the text with runs of white space collapsed.
func (e element) words() string {
	return strings.Join(strings.Fields(e.text), " ")
}

// parseElements lists every element in the order they end.
func parseElements(data []byte) ([]element, error) {
	data = bytes.TrimPrefix(data, []byte("\ufeff"))
	decoder := xml.NewDecoder(bytes.NewReader(data))
	decoder.CharsetReader = charsetReader
	var open, done []element
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return done, nil
		}
		if err != nil {
			return nil, err
		}
		switch t := token.(type) {
		case xml.StartElement:
			attrs := slices.Clone(t.Attr)
			open = append(open, element{name: t.Name.Local, attrs: attrs})
		case xml.EndElement:
			// The decoder has checked that the tags match.
			done = append(done, open[len(open)-1])
			open = open[:len(open)-1]
		case xml.CharData:
			if len(open) > 0 {
				open[len(open)-1].text += string(t)
			}
		}
	}
}

// charsetReader decodes a document that declares an encoding other than UTF-8.
func charsetReader(name string, input io.Reader) (io.Reader, error) {
	encoding, err := ianaindex.IANA.Encoding(name)
	if err != nil || encoding == nil {
		return nil, fmt.Errorf("unknown encoding: %q", name)
	}
	return encoding.NewDecoder().Reader(input), nil
}

func fromElements(elements []element) book {
	find := func(match func(element) bool) element {
		i := slices.IndexFunc(elements, match)
		if i < 0 {
			return element{}
		}
		return elements[i]
	}
	first := func(name string) string {
		return find(func(e element) bool {
			return e.name == name && e.words() != ""
		}).words()
	}
	// EPUB 3 writes <meta property="...">, and says more about an element
	// with <meta refines="#id" ...>. An id of "" means one that refines none.
	property := func(name, id string) element {
		refines := ""
		if id != "" {
			refines = "#" + id
		}
		return find(func(e element) bool {
			return e.name == "meta" && e.attr("property") == name &&
				e.attr("refines") == refines
		})
	}
	// calibre, and most EPUB 2 files, write <meta name="..." content="...">.
	named := func(name string) string {
		return find(func(e element) bool {
			return e.name == "meta" && e.attr("name") == name
		}).attr("content")
	}

	var authors []string
	for _, e := range elements {
		if e.name != "creator" || e.words() == "" {
			continue
		}
		role := e.attr("role")
		if id := e.attr("id"); role == "" && id != "" {
			role = property("role", id).words()
		}
		if role == "" || role == "aut" {
			authors = append(authors, e.words())
		}
	}

	series, position := named("calibre:series"), named("calibre:series_index")
	collection := property("belongs-to-collection", "")
	if words := collection.words(); words != "" {
		series = words
	}
	if id := collection.attr("id"); id != "" {
		if words := property("group-position", id).words(); words != "" {
			position = words
		}
	}
	// Dates often carry a time, as in 1813-01-28T00:00:00+00:00.
	date, _, _ := strings.Cut(first("date"), "T")

	return book{
		title:       first("title"),
		authors:     authors,
		series:      series,
		seriesIndex: position,
		date:        date,
		publisher:   first("publisher"),
		language:    first("language"),
		description: first("description"),
	}
}
