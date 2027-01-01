package books

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/belak/jeeves/internal/core"
)

const (
	dcSpace = "http://purl.org/dc/elements/1.1/"
	// noLanguage is BCP 47's code for a language that isn't known.
	noLanguage = "und"
)

// Write replaces an EPUB 3's metadata with these fields, apart from what always
// stays. Everything outside the metadata is copied as it is.
func (Kind) Write(
	path string, fields core.Fields, _ []core.Extra, _ core.Content,
) error {
	book, err := openEPUB(path)
	if err != nil {
		return err
	}
	defer book.close()
	if err := book.checkVersion(); err != nil {
		return err
	}
	document, err := book.rewrite(fields)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	if err := book.copyWith(&out, map[string][]byte{book.path: document}); err != nil {
		return err
	}
	return os.WriteFile(path, out.Bytes(), 0o600)
}

// Check returns why these fields can't be written to an EPUB, if they can't.
func (Kind) Check(path string, fields core.Fields) error {
	book, err := openEPUB(path)
	if err != nil {
		return err
	}
	defer book.close()
	if err := book.checkVersion(); err != nil {
		return err
	}
	_, err = book.rewrite(fields)
	return err
}

// copyWith writes the archive with other contents for some files. Nil leaves a
// file out, and a name that isn't there adds one. The rest isn't even
// decompressed.
func (b *book) copyWith(out io.Writer, edits map[string][]byte) error {
	archive := zip.NewWriter(out)
	if err := archive.SetComment(b.archive.Comment); err != nil {
		return err
	}
	put := func(header *zip.FileHeader, content []byte) error {
		w, err := archive.CreateHeader(header)
		if err == nil {
			_, err = w.Write(content)
		}
		return err
	}
	done := map[string]bool{}
	for _, file := range b.archive.File {
		content, edited := edits[file.Name]
		switch {
		case edited && content == nil:
			continue
		case !edited || done[file.Name]:
			if err := archive.Copy(file); err != nil {
				return fmt.Errorf("%s: %w", file.Name, err)
			}
			continue
		}
		done[file.Name] = true
		err := put(&zip.FileHeader{
			Name: file.Name, Comment: file.Comment, Method: zip.Deflate,
			Modified: file.Modified, ExternalAttrs: file.ExternalAttrs,
		}, content)
		if err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(edits)) {
		if done[name] || edits[name] == nil {
			continue
		}
		err := put(&zip.FileHeader{Name: name, Method: zip.Deflate}, edits[name])
		if err != nil {
			return err
		}
	}
	return archive.Close()
}

// checkVersion refuses anything but EPUB 3.
func (b *book) checkVersion() error {
	version := b.document.version
	switch {
	case version == "":
		return errors.New("doesn't say which version of EPUB it is")
	case !b.isCurrent():
		return fmt.Errorf("is EPUB %s, and only EPUB 3 can be written: "+
			"import the book again to convert it", version)
	}
	return nil
}

func (b *book) isCurrent() bool {
	version := b.document.version
	return version == "3" || strings.HasPrefix(version, "3.")
}

// rewrite returns the package document with these fields, after reading them
// back from it.
func (b *book) rewrite(fields core.Fields) ([]byte, error) {
	data, err := b.read(b.path)
	if err != nil {
		return nil, err
	}
	text, hadMark := bytes.CutPrefix(data, byteOrderMark)
	if text, err = inUTF8(text); err != nil {
		return nil, fmt.Errorf("%s: %w", b.path, err)
	}
	// Again, since the places of elements are those in the new text.
	old, err := parseDocument(text)
	if err == nil {
		err = old.checkPlace(text)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.path, err)
	}
	before, after := old.strip(text)
	taken, err := takenIDs(before, after)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.path, err)
	}
	elements, err := old.elementsFor(fields, text, taken)
	if err != nil {
		return nil, err
	}
	out := bytes.Join([][]byte{before, elements, after}, nil)
	written, err := parseDocument(out)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.path, err)
	}
	if err := sameFields(written, fields); err != nil {
		return nil, err
	}
	if hadMark {
		out = append(bytes.Clone(byteOrderMark), out...)
	}
	return out, nil
}

var declaredEncoding = regexp.MustCompile(
	`^<\?xml\s[^>]*?encoding\s*=\s*["']([^"']+)["']`)

// inUTF8 converts a document that declares another encoding, which EPUB 3
// doesn't allow.
func inUTF8(text []byte) ([]byte, error) {
	found := declaredEncoding.FindSubmatchIndex(text)
	if found == nil || strings.EqualFold(string(text[found[2]:found[3]]), "utf-8") {
		return text, nil
	}
	decoder, err := charsetReader(
		string(text[found[2]:found[3]]), bytes.NewReader(text[found[3]:]))
	if err != nil {
		return nil, err
	}
	rest, err := io.ReadAll(decoder)
	if err != nil {
		return nil, err
	}
	return bytes.Join([][]byte{text[:found[2]], []byte("UTF-8"), rest}, nil), nil
}

// checkPlace makes sure that there is one place for metadata.
func (d document) checkPlace(text []byte) error {
	switch {
	case d.blocks > 1:
		return errors.New("has more than one metadata element")
	case d.blocks == 0 || bytes.HasSuffix(text[:d.inside[0]], []byte("/>")):
		return errors.New("has no metadata")
	}
	return nil
}

const space = " \t\r\n"

// strip takes out the elements of the metadata that don't always stay, and
// returns the text before and after the place for new ones.
func (d document) strip(text []byte) (before, after []byte) {
	m := metadata{d.metadata, make([]bool, len(d.metadata))}
	m.skipKept(d.unique)
	at := 0
	for i, e := range d.metadata {
		if !m.used[i] {
			before = append(before, bytes.TrimRight(text[at:e.start], space)...)
			at = e.end
		}
	}
	last := text[at:d.inside[1]]
	trimmed := bytes.TrimRight(last, space)
	before = append(before, trimmed...)
	gap := last[len(trimmed):]
	if len(gap) == 0 {
		gap = []byte("\n")
	}
	return before, append(bytes.Clone(gap), text[d.inside[1]:]...)
}

// takenIDs are the IDs in a document, and those that something refines.
func takenIDs(parts ...[]byte) (map[string]bool, error) {
	out := map[string]bool{}
	decoder := newDecoder(bytes.Join(parts, nil))
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if start, ok := token.(xml.StartElement); ok {
			out[attr(start.Attr, "id")] = true
			out[strings.TrimPrefix(attr(start.Attr, "refines"), "#")] = true
		}
	}
}

// elementWriter writes the children of a <metadata>.
type elementWriter struct {
	out strings.Builder
	// dc declares the prefix of Dublin Core where the document doesn't.
	dc string
	// prefix is that of the package document's own elements, such as "opf:".
	prefix string
	taken  map[string]bool
	err    error
}

var escaper = strings.NewReplacer(
	"&", "&amp;", "<", "&lt;", ">", "&gt;", "\r", "&#xD;")

// id returns an ID that isn't taken, which starts with this name.
func (w *elementWriter) id(name string) string {
	for w.taken[name] {
		name += "_"
	}
	w.taken[name] = true
	return name
}

// put adds an element of Dublin Core for a field, unless it has no value. The
// id can be empty.
func (w *elementWriter) put(field, name, id, value string) {
	if value == "" {
		return
	}
	attrs := w.dc
	if id != "" {
		attrs += ` id="` + id + `"`
	}
	w.line(field, "dc:"+name, attrs, value)
}

// meta adds what a property is, of the element with this ID if there is one.
func (w *elementWriter) meta(field, id, property, attrs, value string) {
	if id != "" {
		attrs = ` refines="#` + id + `"` + attrs
	}
	w.line(field, w.prefix+"meta", ` property="`+property+`"`+attrs, value)
}

func (w *elementWriter) line(field, name, attrs, value string) {
	if w.err == nil && (!utf8.ValidString(value) ||
		strings.ContainsFunc(value, notInXML)) {
		w.err = fmt.Errorf("%s has a character that can't be written", field)
	}
	fmt.Fprintf(&w.out, "\n    <%s%s>%s</%s>",
		name, attrs, escaper.Replace(value), name)
}

func notInXML(c rune) bool {
	return c < ' ' && !strings.ContainsRune(space, c) || c == '\ufffe' ||
		c == '\uffff'
}

// people adds those of a field, with their role as a MARC code.
func (w *elementWriter) people(
	field, element, role string, names, sortNames core.List,
) {
	for i, name := range names {
		id := w.id(fmt.Sprint(field, i+1))
		w.put(field, element, id, name)
		w.meta(field, id, "role", ` scheme="marc:relators"`, role)
		if len(sortNames) > 0 {
			w.meta("author_sort", id, "file-as", "", sortNames[i])
		}
	}
}

// elementsFor returns the elements that hold these fields.
func (d document) elementsFor(
	fields core.Fields, text []byte, taken map[string]bool,
) ([]byte, error) {
	authors, _ := fields["author"].(core.List)
	sortNames, _ := fields["author_sort"].(core.List)
	if len(sortNames) > 0 && len(sortNames) != len(authors) {
		return nil, fmt.Errorf("author_sort has to be as long as author: %d and %d",
			len(sortNames), len(authors))
	}
	translators, _ := fields["translator"].(core.List)
	get := func(name string) string {
		value, _ := fields[name].(core.Text)
		return string(value)
	}

	w := elementWriter{taken: taken, prefix: d.prefix(text)}
	if !d.hasDC {
		w.dc = ` xmlns:dc="` + dcSpace + `"`
	}
	id := w.id("title")
	w.put("title", "title", id, get("title"))
	w.meta("title", id, "title-type", "", "main")
	if subtitle := get("subtitle"); subtitle != "" {
		id := w.id("subtitle")
		w.put("subtitle", "title", id, subtitle)
		w.meta("subtitle", id, "title-type", "", "subtitle")
	}
	w.people("author", "creator", "aut", authors, sortNames)
	w.people("translator", "contributor", "trl", translators, nil)
	if series := get("series"); series != "" {
		id := w.id("series")
		w.meta("series", "", "belongs-to-collection", ` id="`+id+`"`, series)
		w.meta("series", id, "collection-type", "", "series")
		if index := get("series_index"); index != "" {
			w.meta("series_index", id, "group-position", "", index)
		}
	}
	if isbn := get("isbn"); isbn != "" {
		w.put("isbn", "identifier", "", "urn:isbn:"+isbn)
	}
	if id := get("id"); id != "" {
		w.put("id", "identifier", "", "jeeves:"+id)
	}
	w.put("date", "date", "", get("date"))
	w.put("publisher", "publisher", "", get("publisher"))
	// EPUB requires one.
	language := get("language")
	if language == "" {
		language = noLanguage
	}
	w.put("language", "language", "", language)
	w.put("description", "description", "", get("description"))
	return []byte(w.out.String()), w.err
}

// prefix is the one that the metadata element itself has, with its colon.
func (d document) prefix(text []byte) string {
	tag := text[:d.inside[0]]
	tag = tag[bytes.LastIndexByte(tag, '<')+1:]
	if i := bytes.Index(tag, []byte(":metadata")); i > 0 &&
		!bytes.ContainsAny(tag[:i], space) {
		return string(tag[:i+1])
	}
	return ""
}

// sameFields makes sure that a document says what it should.
func sameFields(d document, want core.Fields) error {
	got, _ := readMetadata(d)
	for _, def := range schema.Fields {
		if def.InFiles() && !reflect.DeepEqual(got[def.Name], want[def.Name]) {
			return fmt.Errorf("%s can't be %s in an EPUB, which would hold %s",
				def.Name, quoted(want[def.Name]), quoted(got[def.Name]))
		}
	}
	return nil
}

// quoted shows a value, with only the ends of a long text.
func quoted(value core.Value) string {
	const most = 60
	switch v := value.(type) {
	case core.Text:
		if text := []rune(string(v)); len(text) > most {
			return fmt.Sprintf("%q...%q",
				string(text[:most/2]), string(text[len(text)-most/2:]))
		}
		return fmt.Sprintf("%q", string(v))
	case core.List:
		return fmt.Sprintf("%q", []string(v))
	}
	return "nothing"
}
