package books

import (
	"errors"
	"fmt"
	"maps"

	"github.com/belak/jeeves/internal/core"
)

// CheckInput accepts any files, since a folder says nothing about its books.
func (Kind) CheckInput(_, _ []string) error { return nil }

// ArchiveFormat only gives a book its extension, since Clean made an EPUB of it.
func (Kind) ArchiveFormat(string) (core.ArchiveFormat, error) {
	return core.ArchiveFormat{Extension: ".epub"}, nil
}

// Verify has nothing to add, since hashing a book reads all chapters and finds
// any protection.
func (Kind) Verify(string) (core.Verified, error) {
	return core.Verified{}, nil
}

// Describe gives books a key in the order that they are in, and what they say
// about themselves, after the tidy-up rules. Only descriptions are left out,
// since those in files are often marketing.
func (k Kind) Describe(files []core.InputFile) ([]core.Described, error) {
	out := make([]core.Described, len(files))
	books := make([]core.File, len(files))
	for i, file := range files {
		fields := maps.Clone(file.Fields)
		delete(fields, "description")
		if fields["isbn"] == nil {
			isbn, err := uniqueISBN(file.Path)
			if err != nil {
				return nil, err
			}
			if isbn != "" {
				fields["isbn"] = core.Text(isbn)
			}
		}
		if text(fields["series"]) != text(files[0].Fields["series"]) {
			return nil, errors.New("these books aren't all of one series, " +
				"so import them one at a time")
		}
		books[i] = core.File{
			Key: core.FileKey(fmt.Sprintf("b%02d", i+1)), Fields: fields}
	}
	// An ISBN that is dropped shows in the review.
	tidied, _, err := k.Normalize(
		core.Item{Fields: core.Fields{}, Files: books}, nil)
	if err != nil {
		return nil, err
	}
	// Derive only knows the author of a book without a series.
	first := tidied.Files[0].Fields
	authors, _ := first["author"].(core.List)
	for i, file := range tidied.Files {
		if text(first["series"]) != "" && len(authors) > 0 {
			file.Fields["series_author"] = core.Text(authors[0])
		}
		out[i] = core.Described{Key: file.Key, Fields: file.Fields}
	}
	return out, nil
}

// uniqueISBN is the ISBN of a book whose unique identifier is one. It isn't
// read as a field, since it can't be changed.
func uniqueISBN(path string) (string, error) {
	book, err := openEPUB(path)
	if err != nil {
		return "", err
	}
	defer book.close()
	m := metadata{elements: book.document.metadata}
	for i, e := range m.elements {
		if e.Local != "identifier" || e.attr("id") != book.document.unique {
			continue
		}
		if isbn, ok := m.isbnIn(i); ok {
			if tidied, ok := tidyISBN(isbn); ok {
				return tidied, nil
			}
		}
	}
	return "", nil
}
