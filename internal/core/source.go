package core

import (
	"time"

	"github.com/belak/jeeves/internal/fetch"
)

// Importer handles local input, including imports from embedded metadata.
type Importer interface {
	// CheckInput refuses input that can't become an item. The names are
	// relative to the input folder, with slashes.
	CheckInput(media, others []string) error
	// Verify checks a file's content, beyond what reading it does.
	Verify(path string) (Verified, error)
	// Describe gives files keys and values without an entry.
	Describe(files []InputFile) ([]Described, error)
}

// Source provides external metadata. IDs are those of the lockfile.
type Source interface {
	// ParseID reads an ID or URL that a user gave.
	ParseID(text string) (string, error)
	// Identify returns the ID of the entry that the files' tags name.
	Identify(files []InputFile) (string, bool)
	// SearchHelp says what Search takes, for a prompt.
	SearchHelp() string
	// Search finds entries for the text, or for the files if it is empty.
	Search(
		files []InputFile, text string, cache fetch.Cache,
	) ([]Candidate, error)
	// Fetch gets an entry.
	Fetch(id string, cache fetch.Cache) (Entry, error)
	// Assign returns the part that each file is, or -1, and warnings about
	// matches that are in doubt.
	Assign(
		files []InputFile, parts []Part, cache fetch.Cache,
	) ([]int, []string, error)
}

// Collector is a Source with entries that grow, such as series, so that having
// only some parts is normal. Its parts have no keys.
type Collector interface {
	// NextKey returns the key for a new file beside those with the keys taken.
	NextKey(taken []FileKey) FileKey
	// PartsName is what parts are called, such as "books".
	PartsName() string
}

// Verified is what checking a file found.
type Verified struct {
	Length time.Duration // or 0 to keep what reading found
	// Warning is about the file, to be shown after its name.
	Warning string
	// MaybeCut says that nothing in the file tells whether it was cut short.
	MaybeCut bool
}

// InputFile is a media file that is being imported.
type InputFile struct {
	Name   string // relative to the input folder
	Path   string // where it is, or its clean copy
	Fields Fields
	Length time.Duration // 0 if not known
}

// Entry is one entry of a metadata source.
type Entry struct {
	ID          string
	Description string
	Fields      Fields // the item's
	Parts       []Part
}

// Part is one part of an entry, such as a track, which a file can be.
type Part struct {
	Key    FileKey // empty if the Source is a Collector
	ID     string  // its own ID in the metadata source
	Fields Fields
	Length time.Duration // 0 if not known
	// Former are the IDs of parts that were merged into this one.
	Former []string
	// Uncounted is a part that nobody misses, such as an omnibus in a series.
	Uncounted bool
}

// Candidate is an entry that a search found.
type Candidate struct {
	ID          string
	Description string
}

// Described is a file's key and values.
type Described struct {
	Key    FileKey
	Fields Fields
}
