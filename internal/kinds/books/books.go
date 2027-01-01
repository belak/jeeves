// Package books is the kind for books as EPUB files. They can only be read.
package books

import (
	_ "embed"
	"errors"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/belak/jeeves/internal/core"
)

//go:embed library.toml
var defaultConfig string

// Kind is the books kind.
type Kind struct{}

var (
	_ core.Kind       = Kind{}
	_ core.Normalizer = Kind{}
)

var schema = &core.Schema{
	Fields: []core.FieldDef{
		{Name: "title", Required: true},
		{Name: "author", Type: core.TypeList},
		{Name: "series"},
		{Name: "series_index"},
		{Name: "date", Type: core.TypeDate},
		{Name: "year", Type: core.TypeInt, Role: core.RoleNameOnly},
		{Name: "publisher"},
		{Name: "language"},
		{Name: "description"},
	},
}

// Schema lists the fields of books.
func (Kind) Schema() *core.Schema { return schema }

// DefaultConfig is the library.toml of a new library of books.
func (Kind) DefaultConfig() string { return defaultConfig }

// IsMedia says whether a file is an EPUB, by its name.
func (Kind) IsMedia(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".epub")
}

// Read reads an EPUB's metadata. Its hash says nothing about swaps yet.
func (Kind) Read(path string) (core.FileData, error) {
	book, err := readEPUB(path)
	if err != nil {
		return core.FileData{}, err
	}
	return core.FileData{
		Fields:   book.fields(),
		HashType: core.HashUnstable,
	}, nil
}

// Hash fails, since books have no content hash yet.
func (Kind) Hash(string) (core.ContentHash, error) {
	return "", errors.New("books can't be hashed yet")
}

// Normalize changes nothing, since books have no tidy-up rules yet.
func (Kind) Normalize(
	item core.Item, _ core.Settings,
) (core.Item, []core.Warning, error) {
	item.Fields = newBook(item.Fields).fields()
	return item, nil, nil
}

// Derive fills in the year.
func (Kind) Derive(item core.Item) core.Item {
	date, ok := item.Fields["date"].(core.Text)
	if !ok || len(date) < 4 {
		return item
	}
	if year, err := strconv.ParseInt(string(date[:4]), 10, 64); err == nil {
		item.Fields["year"] = core.Int(year)
	}
	return item
}
