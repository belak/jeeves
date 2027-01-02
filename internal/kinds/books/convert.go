package books

// Making plain EPUB 3 of what import is given. calibre removes Kobo's markup
// and upgrades EPUB 2, and what it makes is checked.

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/belak/jeeves/internal/core"
)

const (
	unkepubify = "calibre-debug"
	polish     = "ebook-polish"
)

// ArchiveFormat says what has to be done to a book, by its content.
func (Kind) ArchiveFormat(path string) (core.ArchiveFormat, error) {
	book, err := openEPUB(path)
	if err != nil {
		return core.ArchiveFormat{}, err
	}
	defer book.close()
	fonts, _, err := book.encryption()
	if err != nil {
		return core.ArchiveFormat{}, err
	}
	var steps, programs []string
	if len(fonts) > 0 {
		steps = append(steps, "given readable fonts")
	}
	if book.isKEPUB() {
		steps = append(steps, "freed of Kobo's markup")
		programs = append(programs, unkepubify)
	}
	if !book.isCurrent() {
		steps = append(steps, "upgraded to EPUB 3")
		programs = append(programs, polish)
	}
	for _, program := range programs {
		if _, err := exec.LookPath(program); err != nil {
			return core.ArchiveFormat{}, fmt.Errorf("needs calibre to be "+
				"converted, and its %s isn't on the PATH", program)
		}
	}
	out := core.ArchiveFormat{Extension: ".epub"}
	if len(steps) == 0 {
		return out, nil
	}
	last := len(steps) - 1
	out.Review = steps[last]
	if last > 0 {
		out.Review = strings.Join(steps[:last], ", ") + " and " + steps[last]
	}
	out.Progress = "converting"
	out.Check = func(fields core.Fields) error {
		book, err := openEPUB(path)
		if err != nil {
			return err
		}
		defer book.close()
		_, err = book.rewrite(fields)
		return err
	}
	out.Produce = func(from, to string, write func(string) error) error {
		if err := convert(from, to); err != nil {
			return err
		}
		return write(to)
	}
	return out, nil
}

// convert makes a plain EPUB 3 of a book, whose folder is free to use.
func convert(from, to string) error {
	work, err := os.MkdirTemp(filepath.Dir(from), "convert-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	original, err := openEPUB(from)
	if err != nil {
		return err
	}
	defer original.close()
	before, err := original.outline()
	if err != nil {
		return err
	}

	// First, while the identifiers are as they were.
	fonts, err := original.plainFonts()
	if err != nil {
		return err
	}
	// calibre drops the .kepub from the name of what it makes.
	at := filepath.Join(work, "book.kepub.epub")
	if err := original.save(at, fonts); err != nil {
		return err
	}
	if original.isKEPUB() {
		made := filepath.Join(work, "book.epub")
		err := runCalibre(work, made, unkepubify, "--un-kepubify", at)
		if err != nil {
			return err
		}
		at = made
	}
	if !original.isCurrent() {
		made := filepath.Join(work, "upgraded.epub")
		err := runCalibre(work, made, polish, "--upgrade-book", at, made)
		if err != nil {
			return err
		}
		at = made
	}

	converted, err := openEPUB(at)
	if err != nil {
		return fmt.Errorf("what calibre made can't be read: %w", err)
	}
	defer converted.close()
	var edits map[string][]byte
	if !original.isCurrent() {
		if edits, err = converted.putBack(original); err != nil {
			return err
		}
	}
	if err := converted.save(to, edits); err != nil {
		return err
	}
	result, err := openEPUB(to)
	if err != nil {
		return fmt.Errorf("what calibre made can't be read: %w", err)
	}
	defer result.close()
	switch {
	case !result.isCurrent():
		return errors.New("calibre didn't make it an EPUB 3")
	case result.isKEPUB():
		return errors.New("calibre left some of Kobo's markup")
	}
	after, err := result.outline()
	if err != nil {
		return fmt.Errorf("what calibre made can't be read: %w", err)
	}
	return before.compare(after, "calibre")
}

// save writes the book to a new file, with edits as for copyWith.
func (b *book) save(path string, edits map[string][]byte) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	return errors.Join(b.copyWith(file, edits), file.Close())
}

// runCalibre runs one of calibre's programs, which has to make the file made.
// It gets no settings of the user's.
func runCalibre(work, made, program string, args ...string) error {
	cmd := exec.Command(program, args...)
	cmd.Env = append(os.Environ(),
		"CALIBRE_CONFIG_DIRECTORY="+filepath.Join(work, "config"),
		"CALIBRE_TEMP_DIR="+work)
	out, err := cmd.CombinedOutput()
	if err != nil {
		// Only the last line of a traceback says what went wrong.
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		return fmt.Errorf("%s failed: %w: %s",
			program, err, strings.TrimSpace(lines[len(lines)-1]))
	}
	if _, err := os.Stat(made); err != nil {
		return fmt.Errorf("%s made nothing", program)
	}
	return nil
}

// pages are the items that hold markup, which aren't all in the reading order.
func (b *book) pages() []manifestItem {
	return slices.DeleteFunc(slices.Clone(b.document.items),
		func(item manifestItem) bool {
			return !strings.Contains(item.mediaType, "html")
		})
}

// isKEPUB says whether a book has any of what Kobo adds for its reader. A page
// that can't be read counts as having none.
func (b *book) isKEPUB() bool {
	if slices.ContainsFunc(b.document.items, func(item manifestItem) bool {
		return path.Base(item.href) == "kobo.js"
	}) {
		return true
	}
	return slices.ContainsFunc(b.pages(), func(item manifestItem) bool {
		data, err := b.read(b.resolve(item.href))
		if err != nil {
			return false
		}
		decoder := newDecoder(data)
		for {
			token, err := decoder.Token()
			if err != nil {
				return false
			}
			if start, ok := token.(xml.StartElement); ok && isKoboMarkup(start) {
				return true
			}
		}
	})
}

func isKoboMarkup(start xml.StartElement) bool {
	id := attr(start.Attr, "id")
	switch start.Name.Local {
	case "span":
		return slices.Contains(
			strings.Fields(attr(start.Attr, "class")), "koboSpan")
	case "div":
		return id == "book-columns" || id == "book-inner"
	case "style":
		return id == "kobostylehacks" || id == "koboSpanStyle"
	case "script":
		return path.Base(attr(start.Attr, "src")) == "kobo.js"
	}
	return false
}

func isNCX(item manifestItem) bool {
	return item.mediaType == "application/x-dtbncx+xml"
}

// putBack returns the edits that undo what calibre's upgrade does too much: it
// removes the table of contents for older readers, and writes the unique
// identifier in another way, which that table and others refer to.
func (b *book) putBack(original *book) (map[string][]byte, error) {
	edits := map[string][]byte{}
	var table *manifestItem
	i := slices.IndexFunc(original.document.items, isNCX)
	if i >= 0 && !slices.ContainsFunc(b.document.items, isNCX) {
		item := original.document.items[i]
		name := original.resolve(item.href)
		if original.has(name) {
			content, err := original.read(name)
			if err != nil {
				return nil, err
			}
			table, edits[name] = &item, content
		}
	}
	text, err := b.read(b.path)
	if err != nil {
		return nil, err
	}
	text, err = inUTF8(bytes.TrimPrefix(text, byteOrderMark))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.path, err)
	}
	unique := slices.IndexFunc(original.document.metadata, func(e element) bool {
		return e.Local == "identifier" &&
			e.attr("id") == original.document.unique
	})
	identifier := ""
	if unique >= 0 && b.document.unique == original.document.unique {
		identifier = original.document.metadata[unique].words()
	}
	edits[b.path], err = withOriginals(text, b.document.unique, identifier, table)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.path, err)
	}
	return edits, nil
}

// withOriginals changes the text of a package document's unique identifier,
// unless it is empty, and adds a table of contents, unless it is nil.
func withOriginals(
	text []byte, unique, identifier string, table *manifestItem,
) ([]byte, error) {
	w := elementWriter{}
	if table != nil {
		var err error
		if w.taken, err = takenIDs(text); err != nil {
			return nil, err
		}
	}
	id := ""
	if table != nil {
		id = w.id(table.id)
	}
	var out bytes.Buffer
	at := 0
	// replace puts something in the place of the text between two offsets.
	replace := func(start, end int, with string) {
		out.Write(text[at:start])
		out.WriteString(with)
		at = end
	}
	decoder := newDecoder(text)
	inside := -1 // where the content of the unique identifier starts
	for {
		start := int(decoder.InputOffset())
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		end := int(decoder.InputOffset())
		switch t := token.(type) {
		case xml.StartElement:
			switch {
			case t.Name.Local == "identifier" && identifier != "" &&
				attr(t.Attr, "id") == unique:
				inside = end
			case t.Name.Local == "spine" && table != nil &&
				attr(t.Attr, "toc") == "":
				name := start + bytes.Index(text[start:end], []byte("spine")) +
					len("spine")
				replace(name, name, ` toc="`+id+`"`)
			}
		case xml.EndElement:
			switch {
			case t.Name.Local == "identifier" && inside >= 0:
				replace(inside, start, escaper.Replace(identifier))
				inside = -1
			case t.Name.Local == "manifest" && table != nil && start < end:
				tag := text[start:end]
				prefix := string(tag[2:bytes.Index(tag, []byte("manifest"))])
				replace(start, start, fmt.Sprintf(
					"  <%sitem id=\"%s\" href=\"%s\" media-type=\"%s\"/>\n  ",
					prefix, attrEscaper.Replace(id),
					attrEscaper.Replace(table.href), table.mediaType))
			}
		}
	}
	out.Write(text[at:])
	return out.Bytes(), nil
}

var attrEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", `"`, "&quot;")
