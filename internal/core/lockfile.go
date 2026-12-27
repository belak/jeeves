package core

import (
	"bytes"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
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
	return out.bytes()
}

// tomlWriter writes the few kinds of values that Jeeves's own files hold.
type tomlWriter struct{ buffer bytes.Buffer }

func (w *tomlWriter) bytes() []byte { return w.buffer.Bytes() }

func (w *tomlWriter) table(names ...string) {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = tomlKey(name)
		// A file's key is always quoted, as DESIGN.md shows them.
		if i > 0 {
			quoted[i] = tomlString(name)
		}
	}
	fmt.Fprintf(&w.buffer, "\n[%s]\n", strings.Join(quoted, "."))
}

func (w *tomlWriter) value(key string, value any) {
	fmt.Fprintf(&w.buffer, "%s = %s\n", tomlKey(key), tomlValue(value))
}

func tomlKey(key string) string {
	bare := key != "" && strings.Trim(key, "abcdefghijklmnopqrstuvwxyz"+
		"ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") == ""
	if bare {
		return key
	}
	return tomlString(key)
}

func tomlString(s string) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, c := range s {
		switch {
		case c == '"' || c == '\\':
			out.WriteRune('\\')
			out.WriteRune(c)
		case c == '\n':
			out.WriteString(`\n`)
		case c == '\t':
			out.WriteString(`\t`)
		case c < ' ' || c == 0x7f:
			fmt.Fprintf(&out, `\u%04X`, c)
		default:
			out.WriteRune(c)
		}
	}
	out.WriteByte('"')
	return out.String()
}

// tomlValue writes a value as go-toml decodes it.
func tomlValue(value any) string {
	switch v := value.(type) {
	case string:
		return tomlString(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case bool:
		return strconv.FormatBool(v)
	case []any:
		items := make([]string, len(v))
		for i, item := range v {
			items[i] = tomlValue(item)
		}
		return "[" + strings.Join(items, ", ") + "]"
	case map[string]any:
		var pairs []string
		for _, key := range slices.Sorted(maps.Keys(v)) {
			pairs = append(pairs, tomlKey(key)+" = "+tomlValue(v[key]))
		}
		return "{" + strings.Join(pairs, ", ") + "}"
	case time.Time:
		return v.Format(time.RFC3339Nano)
	case fmt.Stringer: // go-toml's local dates and times
		return v.String()
	}
	panic(fmt.Sprintf("unknown TOML value: %T", value))
}
