package core

// Manifests, which say what each item of a synced library was made from, and
// which files are its own.

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
	"golang.org/x/text/unicode/norm"
)

// How a file of a synced library was made, besides the value of convert.
const (
	madeCopy  = "copy"
	madeAdded = "added" // put beside the item's files by the settings
)

type manifest struct {
	id int
	// source is the item's folder in the other library, and path the one here.
	source, path string
	fields       Fields
	names        nameOverrides
	files        []syncedFile
}

// claim is what tells a file of an item from one of someone else's.
type claim struct {
	name        string
	hash        ContentHash
	size        int64
	modified    time.Time
	fingerprint string
}

// syncedFile is one file of an item here. One without a key is added.
type syncedFile struct {
	claim
	key               FileKey
	source            ContentHash // the content hash it was made from
	sourceFingerprint string
	made              string
	fields            Fields
	// other lists what it holds besides fields, as names and values.
	other []string
}

// id tells a file of an item from the others.
func (f syncedFile) id() string {
	if f.key == "" {
		return "+" + f.name
	}
	return string(f.key)
}

func manifestDir(root string) string {
	return filepath.Join(root, dir, "manifest")
}

func manifestPath(root string, id int) string {
	return filepath.Join(manifestDir(root), strconv.Itoa(id)+".toml")
}

// manifests reads them all. Those that can't be read are errors, and their
// files are as anyone else's. next is the first free number.
func (l *Library) manifests() (
	found []*manifest, broken []error, next int, err error,
) {
	entries, err := os.ReadDir(manifestDir(l.Root))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, 1, nil
	}
	if err != nil {
		return nil, nil, 0, invalid(manifestDir(l.Root), err)
	}
	next = 1
	for _, entry := range entries {
		number, ok := strings.CutSuffix(entry.Name(), ".toml")
		// macOS keeps junk beside files on FAT.
		if !ok || isJunk(entry.Name()) {
			continue
		}
		id, err := strconv.Atoi(number)
		if err != nil || strconv.Itoa(id) != number {
			broken = append(broken, invalid(
				filepath.Join(manifestDir(l.Root), entry.Name()),
				errors.New("isn't named like a manifest")))
			continue
		}
		next = max(next, id+1)
		m, err := l.readManifest(id)
		if err != nil {
			broken = append(broken, err)
			continue
		}
		found = append(found, m)
	}
	slices.SortFunc(found, func(a, b *manifest) int { return a.id - b.id })
	found, copies := l.withoutCopies(found)
	return found, append(broken, copies...), next, nil
}

// withoutCopies takes out manifests that are of the same item as another one,
// which leaves no way to tell what either says is true.
func (l *Library) withoutCopies(all []*manifest) ([]*manifest, []error) {
	var broken []error
	copied := map[*manifest]bool{}
	for i, a := range all {
		for _, b := range all[i+1:] {
			if norm.NFC.String(a.source) != norm.NFC.String(b.source) &&
				(fold(a.path) != fold(b.path) || !shareName(a, b)) {
				continue
			}
			copied[a], copied[b] = true, true
			broken = append(broken, invalid(manifestPath(l.Root, b.id),
				fmt.Errorf("is of the same item as %d.toml", a.id)))
		}
	}
	return slices.DeleteFunc(all, func(m *manifest) bool {
		return copied[m]
	}), broken
}

// shareName says whether both name one file. Two items can be in one folder
// for a while, but not with the same files.
func shareName(a, b *manifest) bool {
	return slices.ContainsFunc(a.files, func(one syncedFile) bool {
		return slices.ContainsFunc(b.files, func(other syncedFile) bool {
			return fold(one.name) == fold(other.name)
		})
	})
}

// manifestText is a manifest as it is written.
type manifestText struct {
	Version int                   `toml:"version"`
	Source  string                `toml:"source"`
	Path    string                `toml:"path"`
	Item    map[string]any        `toml:"item,omitempty"`
	Names   map[string]any        `toml:"names,omitempty"`
	File    map[string]*fileText  `toml:"file,omitempty"`
	Extra   map[string]*claimText `toml:"extra,omitempty"`
}

type claimText struct {
	Name     string    `toml:"name"`
	Hash     string    `toml:"hash"`
	Size     int64     `toml:"size"`
	Modified time.Time `toml:"modified"`
}

type fileText struct {
	claimText
	Source            string         `toml:"source"`
	SourceFingerprint string         `toml:"source_fingerprint,omitempty"`
	Fingerprint       string         `toml:"fingerprint,omitempty"`
	Made              string         `toml:"made"`
	Other             []string       `toml:"other,omitempty"`
	Fields            map[string]any `toml:"fields,omitempty"`
	Names             map[string]any `toml:"names,omitempty"`
}

func (l *Library) readManifest(id int) (*manifest, error) {
	path := manifestPath(l.Root, id)
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, invalid(path, err)
	}
	var in manifestText
	decoder := toml.NewDecoder(bytes.NewReader(text))
	if err := decoder.DisallowUnknownFields().Decode(&in); err != nil {
		return nil, invalid(path, err)
	}
	m, err := in.manifest(l.Kind.Schema())
	if err != nil {
		return nil, invalid(path, err)
	}
	m.id = id
	return m, nil
}

// manifest checks what was read. Names have to stay inside the item's folder,
// and paths inside the libraries.
func (in *manifestText) manifest(schema *Schema) (*manifest, error) {
	if in.Version != version {
		return nil, fmt.Errorf("unsupported version: %d", in.Version)
	}
	if !inside(in.Source) || !inside(in.Path) {
		return nil, errors.New("source and path must be inside the libraries")
	}
	var problems []error
	fields := func(table map[string]any) Fields {
		out := Fields{}
		for name, value := range table {
			def := schema.Field(name)
			switch {
			case def == nil:
				problems = append(problems, errors.New("unknown field: "+name))
			case def.Type == TypeData:
				text, _ := value.(string)
				out[name] = Data{Hash: ContentHash(text)}
			default:
				parsed, err := def.parse(value)
				problems = append(problems, err)
				out[name] = parsed
			}
		}
		return out
	}
	claimed := func(c claimText) claim {
		hash, ok := parseContentHash(c.Hash)
		if !ok || !isFileName(c.Name) {
			problems = append(problems, errors.New("not a file: "+c.Name))
		}
		return claim{name: c.Name, hash: hash, size: c.Size, modified: c.Modified}
	}
	m := &manifest{source: in.Source, path: in.Path, fields: fields(in.Item),
		names: nameOverrides{
			item: fields(in.Names), files: map[FileKey]Fields{}}}
	for _, key := range slices.Sorted(maps.Keys(in.File)) {
		file := in.File[key]
		out := syncedFile{claim: claimed(file.claimText), key: FileKey(key),
			source: ContentHash(file.Source), made: file.Made,
			sourceFingerprint: file.SourceFingerprint,
			fields:            fields(file.Fields), other: file.Other}
		out.fingerprint = file.Fingerprint
		if len(file.Names) > 0 {
			m.names.files[out.key] = fields(file.Names)
		}
		m.files = append(m.files, out)
	}
	for _, name := range slices.Sorted(maps.Keys(in.Extra)) {
		one := claimed(*in.Extra[name])
		m.files = append(m.files,
			syncedFile{claim: one, source: one.hash, made: madeAdded})
	}
	return m, errors.Join(problems...)
}

// inside says whether a path of a manifest is one as they are written: below
// its library, and not in a hidden folder.
func inside(p string) bool {
	return filepath.IsLocal(p) && path.Clean(p) == p &&
		!strings.HasPrefix(p, ".") && !strings.Contains(p, "/.")
}

func (m *manifest) encode() []byte {
	values := func(fields Fields) map[string]any {
		out := map[string]any{}
		for name, value := range fields {
			if data, ok := value.(Data); ok {
				out[name] = string(data.Hash)
			} else {
				out[name] = tomlAny(value)
			}
		}
		return out
	}
	text := manifestText{Version: version, Source: m.source, Path: m.path,
		Item: values(m.fields), Names: values(m.names.item),
		File: map[string]*fileText{}, Extra: map[string]*claimText{}}
	for _, f := range m.files {
		c := claimText{f.name, string(f.hash), f.size, f.modified}
		if f.key == "" {
			text.Extra[f.name] = &c
			continue
		}
		text.File[string(f.key)] = &fileText{claimText: c,
			Source: string(f.source), Made: f.made, Other: f.other,
			SourceFingerprint: f.sourceFingerprint, Fingerprint: f.fingerprint,
			Fields: values(f.fields), Names: values(m.names.files[f.key])}
	}
	out, err := toml.Marshal(text)
	if err != nil {
		panic(err) // Strings, numbers, and lists can always be written.
	}
	return out
}

// save writes a manifest in one step. The staging folder of the library has to
// exist.
func (l *Library) saveManifest(m *manifest) error {
	err := os.Mkdir(manifestDir(l.Root), 0o755)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return invalid(manifestDir(l.Root), err)
	}
	return writeSmall(l.Root, manifestPath(l.Root, m.id),
		m.encode())
}

func (l *Library) removeManifest(id int) error {
	path := manifestPath(l.Root, id)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return invalid(path, err)
	}
	crashPoint()
	return flush(manifestDir(l.Root))
}

// sameRecord says whether two manifests say the same.
func sameRecord(a, b *manifest) bool {
	return bytes.Equal(a.encode(), b.encode())
}

// otherOf lists what a file holds besides its fields.
func otherOf(extra []Extra) []string {
	var out []string
	for _, e := range extra {
		var value any = e.Value
		if data, ok := value.(Data); ok {
			value = data.Hash
		}
		out = append(out, norm.NFC.String(fmt.Sprintf("%s %v", e.Name, value)))
	}
	slices.Sort(out)
	return out
}

func sameHoldings(a, b Fields, first, second []string) bool {
	return slices.Equal(first, second) && maps.EqualFunc(a, b, valuesEqual)
}
