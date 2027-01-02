// Package books is the kind for series of books as EPUB files.
package books

import (
	_ "embed"
	"path/filepath"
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
	_ core.Writer     = Kind{}
	_ core.Checker    = Kind{}
	_ core.Importer   = Kind{}
	_ core.Cleaner    = Kind{}

	_ core.ArchiveConverter = Kind{}

	_ core.Source    = Kind{}
	_ core.Collector = Kind{}
)

var schema = &core.Schema{
	Fields: []core.FieldDef{
		{Name: "series"},
		// Names the folder. The book's first author if there is no series.
		{Name: "series_author", Role: core.RoleUnwritten, Required: true},
		{Name: "series_or_title", Role: core.RoleNameOnly},
		{Name: "title", Scope: core.ScopeFile, Required: true},
		{Name: "subtitle", Scope: core.ScopeFile},
		{Name: "author", Type: core.TypeList, Scope: core.ScopeShared},
		// In the order of author, and as long.
		{Name: "author_sort", Type: core.TypeList, Scope: core.ScopeShared,
			Detail: true},
		{Name: "translator", Type: core.TypeList, Scope: core.ScopeShared,
			Local: true},
		{Name: "series_index", Scope: core.ScopeFile},
		// The series index so that names sort by it, such as 02.5.
		{Name: "position", Scope: core.ScopeFile, Role: core.RoleNameOnly},
		{Name: "isbn", Scope: core.ScopeFile, Local: true},
		{Name: "date", Type: core.TypeDate, Scope: core.ScopeFile},
		{Name: "year", Type: core.TypeInt, Scope: core.ScopeFile,
			Role: core.RoleNameOnly},
		{Name: "publisher", Scope: core.ScopeShared, Local: true},
		{Name: "language", Scope: core.ScopeShared, Local: true},
		{Name: "description", Scope: core.ScopeFile},
		{Name: "id", Scope: core.ScopeFile, Role: core.RoleID},
	},
}

// Schema lists the fields of books.
func (Kind) Schema() *core.Schema { return schema }

// DefaultConfig is the library.toml of a new library of books.
func (Kind) DefaultConfig() string { return defaultConfig }

// IsMedia says whether a file is an EPUB or KEPUB, by its name.
func (Kind) IsMedia(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return ext == ".epub" || ext == ".kepub"
}

// Read reads an EPUB's metadata, and the checksums of everything else.
func (Kind) Read(path string) (core.FileData, error) {
	book, err := openEPUB(path)
	if err != nil {
		return core.FileData{}, err
	}
	defer book.close()
	fields, extra := readMetadata(book.document)
	return core.FileData{
		Fields:      fields,
		Extra:       extra,
		HashType:    core.HashSlow,
		Fingerprint: book.fingerprint(),
	}, nil
}

// Hash returns the SHA-256 of the text of an EPUB.
func (Kind) Hash(path string) (core.ContentHash, error) {
	book, err := openEPUB(path)
	if err != nil {
		return "", err
	}
	defer book.close()
	return book.hash()
}
