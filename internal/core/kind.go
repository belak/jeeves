package core

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Kind is what core needs to know about one kind of media.
type Kind interface {
	Schema() *Schema
	// DefaultConfig is the library.toml of a new library.
	DefaultConfig() string
	// IsMedia says whether a file looks like this kind's media, by its name.
	IsMedia(name string) bool
	// Read reads one file's fields.
	Read(path string) (FileData, error)
	// Hash calculates the content hash that Read found too slow to return.
	Hash(path string) (ContentHash, error)
}

// Writer is a kind whose files can be written.
type Writer interface {
	// Write puts these fields in the file at path, which is a copy, and
	// removes every other tag, and every picture that isn't a field or in
	// extra. It leaves the rest of the file as it is. content has the bytes
	// of the Data in fields.
	Write(path string, fields Fields, extra []Extra, content Content) error
}

// Checker is a Writer that can tell what it can't write before the review, so
// that fix doesn't stop halfway through an item.
type Checker interface {
	// Check returns why these fields can't be written to a copy of the file at
	// path, if they can't. It changes nothing.
	Check(path string, fields Fields) error
}

// Content returns the bytes that a Data describes.
type Content func(Data) ([]byte, error)

// Normalizer is a kind with tidy-up rules and calculated fields.
type Normalizer interface {
	// Normalize applies the tidy-up rules to the metadata source's values. The
	// warnings are about values that it dropped.
	Normalize(Item, Settings) (Item, []Warning, error)
	// Derive fills in the fields calculated from others. It runs after the
	// overrides, so that they count.
	Derive(Item) Item
}

// Warning is about a field's value from the metadata source. An override of the
// field settles it. An empty File means the whole item.
type Warning struct {
	File        FileKey
	Field, Text string
}

// Completer fills in desired fields and sidecar files from the available input.
type Completer interface {
	// Complete uses the folder and any offers already fetched by the caller.
	Complete(item *Item, folder Folder, settings Settings) (Completion, error)
}

// Folder is what a Completer sees of an item's folder.
type Folder struct {
	// Current is what the managed files hold, in the order of the item's, and
	// Paths is where they are.
	Current []File
	Paths   []string
	// Identities describe those files in the same order.
	Identities []FileIdentity
	// Others is what isn't managed, by name, with its path.
	Others map[string]string
	// Importing is set for the folder of an input.
	Importing bool
	Cache     Notes
	Progress  func(string)
	// Chosen is what the user chose for an import, if anything.
	Chosen *Offer
	// Offered is what the metadata source has, if it was asked. Unavailable
	// means that it was, but nothing could be got.
	Offered     *Offer
	Unavailable bool
}

// Notes remembers what is slow to work out. Losing them only costs time.
type Notes interface {
	Recall(key string) (string, bool)
	Note(key, value string)
}

// Completion is what a Completer adds to setting fields.
type Completion struct {
	// Files are to be added to the folder.
	Files []NewFile
	// LeftOut are files of an input that aren't copied.
	LeftOut []NewFile
	// Unused is what lost to one of the Files, best first.
	Unused   []Unused
	Warnings []string
	// Content has the bytes of the Data in Files and in the fields it set.
	Content Content
	// RememberCopies can reuse work for verified archive copies, in item order.
	RememberCopies func([]FileIdentity)
}

// Unused is content that lost to what an item gets.
type Unused struct {
	Name string // what it would have been, such as "cover"
	From string
	Data Data
	// To is what it lost to.
	To Data
}

// NewFile is a file in an item's folder.
type NewFile struct {
	Name string
	Data Data
}

// Cleaner is a kind whose input can be in a state that only another program can
// read or repair. All else that an import does is with what Clean makes.
type Cleaner interface {
	// Clean writes a clean copy of the file from to the path to, and returns
	// what it fixed. If that is nothing, from is clean and there is no copy.
	Clean(from, to string) (fixed []string, err error)
}

// ArchiveConverter can transform imported files into an archive format.
type ArchiveConverter interface {
	// ArchiveFormat describes the transformation of the input file at path,
	// which was read and verified before.
	ArchiveFormat(path string) (ArchiveFormat, error)
}

// ArchiveFormat describes the output of a transformation. The zero value
// copies the input in its existing format and writes metadata to the copy.
type ArchiveFormat struct {
	Extension string
	Review    string // e.g. "recompressed", completing "will be ..."
	Progress  string // e.g. "compressing"
	// Check is that of Checker for what Produce makes. It can be nil.
	Check func(fields Fields) error
	// Produce transforms a verified private copy at from into to and checks
	// that the result preserves the intended media. It can call write on
	// either path to apply and verify the approved metadata.
	Produce func(from, to string, write func(path string) error) error
}

// FileData is one file as read.
type FileData struct {
	Fields   Fields
	Extra    []Extra
	HashType HashType
	Hash     ContentHash   // only set when HashType is HashQuick
	Length   time.Duration // how long it plays, or 0 if not known
	// Fingerprint adds content properties absent from the hash, such as
	// playback rate. It stays the same when metadata is rewritten.
	Fingerprint string
}

// FileIdentity describes content independently of its editable metadata.
type FileIdentity struct {
	Hash        ContentHash
	Fingerprint string
}

func (f FileData) identity() FileIdentity {
	return FileIdentity{Hash: f.Hash, Fingerprint: f.Fingerprint}
}

func (f FileIdentity) syncFingerprint() string {
	if f.Hash == "" || f.Fingerprint == "" {
		return string(f.Hash)
	}
	return string(f.Hash) + " " + f.Fingerprint
}

// HashType says what is known of a file's content hash after reading it.
type HashType int

const (
	HashQuick HashType = iota
	// HashSlow means that Kind.Hash has to read the whole file.
	HashSlow
	// HashUnstable changes with the fields, so says nothing about swaps.
	HashUnstable
)

// Settings holds every [normalize] setting of the kind, as in effect.
type Settings map[string]string

// Schema lists what a kind has.
type Schema struct {
	Fields   []FieldDef // in display order
	Settings []Setting
}

// Setting is one that [normalize] accepts.
type Setting struct {
	Name    string
	Choices []string // the first one is the default
}

// FieldDef describes one field.
type FieldDef struct {
	Name     string
	Type     Type
	Scope    Scope
	Role     Role
	Required bool
	// Detail marks bookkeeping, such as IDs, that the review only counts.
	Detail bool
	// Local marks what the metadata source can't know about a file, such as
	// which edition it is. An import keeps the file's own value, as an override.
	Local bool
}

// Type is what a field holds.
type Type int

const (
	TypeText Type = iota
	TypeDate      // YYYY, YYYY-MM, or YYYY-MM-DD
	TypeInt
	TypeBool
	TypeList
	TypeData // only measured fields
)

// Scope is what a field describes.
type Scope int

const (
	// ScopeItem describes the item. Only these can name its folders.
	ScopeItem Scope = iota
	// ScopeShared usually differs by file, but can be set for a whole item.
	ScopeShared
	// ScopeFile always belongs to one file.
	ScopeFile
)

// Role is where a field comes from and goes to.
type Role int

const (
	// RoleStored is in the lockfile and files, and can be overridden.
	RoleStored Role = iota
	// RoleSource is only in the lockfile, for normalizing.
	RoleSource
	// RoleDerived is calculated, and written to files.
	RoleDerived
	// RoleMeasured is calculated from the files' content and written to them.
	RoleMeasured
	// RoleNameOnly is calculated, and only seen by templates.
	RoleNameOnly
	// RoleID is an ID that Jeeves gives a file. It is in the lockfile and the
	// file, and can't be overridden. A kind has at most one such field, which
	// belongs to a file.
	RoleID
	// RoleUnwritten is like RoleStored, except that files don't hold it. It
	// is for what only names folders, such as whose series it is.
	RoleUnwritten
)

// InFiles says whether files hold this field, so that it can be compared.
func (f FieldDef) InFiles() bool {
	return f.Role == RoleStored || f.Role == RoleDerived ||
		f.Role == RoleMeasured || f.Role == RoleID
}

// overridable says whether overrides can set this field.
func (f FieldDef) overridable() bool {
	return f.Role == RoleStored || f.Role == RoleUnwritten
}

// Field returns the field with this name, or nil.
func (s *Schema) Field(name string) *FieldDef {
	i := slices.IndexFunc(s.Fields, func(f FieldDef) bool {
		return f.Name == name
	})
	if i < 0 {
		return nil
	}
	return &s.Fields[i]
}

// settings returns the settings in effect, where later layers win.
func (s *Schema) settings(layers ...map[string]string) Settings {
	out := Settings{}
	for _, setting := range s.Settings {
		out[setting.Name] = setting.Choices[0]
		for _, layer := range layers {
			if value, ok := layer[setting.Name]; ok {
				out[setting.Name] = value
			}
		}
	}
	return out
}

func (s *Schema) checkSetting(name, value string) error {
	for _, setting := range s.Settings {
		if setting.Name != name {
			continue
		}
		if !slices.Contains(setting.Choices, value) {
			return fmt.Errorf("%s must be one of: %s",
				name, strings.Join(setting.Choices, ", "))
		}
		return nil
	}
	return fmt.Errorf("unknown setting: %s", name)
}

// parse converts a TOML value. An empty one is cleared, whatever the type.
func (f FieldDef) parse(value any) (Value, error) {
	// Files can't hold an empty string in a list. Fields that they don't hold
	// keep them, such as a list with empty join phrases.
	if list, ok := value.([]any); ok && f.InFiles() {
		value = slices.DeleteFunc(slices.Clone(list),
			func(v any) bool { return v == "" })
	}
	if list, ok := value.([]any); value == "" || ok && len(list) == 0 {
		return List{}, nil
	}
	var wanted string
	switch f.Type {
	case TypeText:
		if s, ok := value.(string); ok {
			return Text(s), nil
		}
		wanted = "a string"
	case TypeDate:
		if s, ok := value.(string); ok && IsDate(s) {
			return Text(s), nil
		}
		wanted = `a quoted date such as "1959" or "1959-08-17"`
	case TypeInt:
		if n, ok := value.(int64); ok && n >= 0 {
			return Int(n), nil
		}
		wanted = "a whole number, 0 or more"
	case TypeBool:
		if b, ok := value.(bool); ok {
			return Bool(b), nil
		}
		wanted = "true or false"
	case TypeList:
		if list, ok := stringList(value); ok {
			return List(list), nil
		}
		wanted = "a list of strings"
	}
	return nil, fmt.Errorf("%s must be %s", f.Name, wanted)
}

func stringList(value any) ([]string, bool) {
	list, ok := value.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(list))
	for i, v := range list {
		if out[i], ok = v.(string); !ok {
			return nil, false
		}
	}
	return out, true
}

// IsDate says whether s is YYYY, YYYY-MM, or YYYY-MM-DD.
func IsDate(s string) bool {
	parts := strings.Split(s, "-")
	if len(parts) > 3 {
		return false
	}
	for i, part := range parts {
		length := 2
		if i == 0 {
			length = 4
		}
		if len(part) != length || strings.Trim(part, "0123456789") != "" {
			return false
		}
	}
	return true
}
