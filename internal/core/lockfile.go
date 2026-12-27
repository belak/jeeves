package core

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// lockFile is an item's lock.toml with every value as written, so that one
// that is written again loses nothing.
type lockFile struct {
	metadata string
	fetched  any // a TOML date, or nil
	item     map[string]any
	files    []lockEntry // in the order written
}

type lockEntry struct {
	key   FileKey
	table map[string]any
}

func (l *lockFile) name(key FileKey) (string, bool) {
	for _, file := range l.files {
		if file.key == key {
			name, ok := file.table["name"].(string)
			return name, ok
		}
	}
	return "", false
}

func (l *lockFile) setName(key FileKey, name string) bool {
	if _, ok := l.name(key); !ok {
		return false
	}
	for _, file := range l.files {
		if file.key == key {
			file.table["name"] = name
		}
	}
	return true
}

// readLockFile reads and checks the lockfile of the item in folder.
func readLockFile(folder string, schema *Schema) (lockFile, error) {
	top, err := readSection(lockPath(folder))
	if err != nil {
		return lockFile{}, err
	}
	_, raw, err := parseLock(top, filepath.Base(folder), schema)
	return raw, err
}

// encode writes the whole lockfile, with fields in the schema's order.
func (l *lockFile) encode(schema *Schema) []byte {
	var out tomlWriter
	out.value("version", int64(version))
	out.value("metadata", l.metadata)
	if l.fetched != nil {
		out.value("fetched", l.fetched)
	}
	fields := func(table map[string]any) {
		for _, def := range schema.Fields {
			if value, ok := table[def.Name]; ok {
				out.value(def.Name, value)
			}
		}
	}
	if len(l.item) > 0 {
		out.table("item")
		fields(l.item)
	}
	for _, file := range l.files {
		out.table("file", string(file.key))
		for _, name := range []string{"name", "hash", "metadata_id"} {
			if value, ok := file.table[name]; ok {
				out.value(name, value)
			}
		}
		fields(file.table)
	}
	return out.Bytes()
}

// tomlWriter writes Jeeves's own files a value at a time, which keeps them in
// order.
type tomlWriter struct{ bytes.Buffer }

// table starts a table, such as [file.'1-01'].
func (w *tomlWriter) table(name string, key ...string) {
	for _, k := range key {
		name += "." + tomlValue(k)
	}
	fmt.Fprintf(w, "\n[%s]\n", name)
}

func (w *tomlWriter) value(key string, value any) {
	encoder := toml.NewEncoder(w)
	encoder.SetTablesInline(true)
	// Only a value of a type that decoding never gives can't be encoded.
	if err := encoder.Encode(map[string]any{key: value}); err != nil {
		panic(err)
	}
}

// tomlValue writes a value on one line.
func tomlValue(value any) string {
	var out tomlWriter
	out.value("v", value)
	return strings.TrimSuffix(strings.TrimPrefix(out.String(), "v = "), "\n")
}
