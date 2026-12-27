package core

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

// version is the version of the files in .jeeves folders.
const version = 1

// section is a TOML table, with where it is for errors.
type section struct {
	path  string
	name  string // the table's heading, empty for the top level
	table map[string]any
	order []string // the [file.KEY] tables as written, only at the top
}

// readSection reads the TOML file at path.
func readSection(path string) (section, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return section{}, invalid(path, err)
	}
	return parseSection(path, text)
}

// parseSection reads the TOML that the file at path holds.
func parseSection(path string, text []byte) (section, error) {
	s := section{path: path, table: map[string]any{}}
	if err := toml.Unmarshal(text, &s.table); err != nil {
		var decode *toml.DecodeError
		if errors.As(err, &decode) {
			line, column := decode.Position()
			err = fmt.Errorf("line %d, column %d: %w", line, column, err)
		}
		return section{}, invalid(path, err)
	}
	s.order = fileKeys(text)
	return s, nil
}

// fileKeys lists the keys of the file table in the order written, which
// decoding into a map loses. The text must be valid TOML.
func fileKeys(text []byte) []string {
	var keys, table []string
	var parser unstable.Parser
	parser.Reset(text)
	for parser.NextExpression() {
		node := parser.Expression()
		var key []string
		for it := node.Key(); it.Next(); {
			key = append(key, string(it.Node().Data))
		}
		if node.Kind == unstable.KeyValue {
			key = append(slices.Clone(table), key...)
		} else {
			table = key
		}
		if len(key) > 1 && key[0] == "file" && !slices.Contains(keys, key[1]) {
			keys = append(keys, key[1])
		}
	}
	return keys
}

// checkVersion refuses a file that doesn't have a supported version.
func (s section) checkVersion() error {
	switch v, ok := s.table["version"].(int64); {
	case !ok:
		return s.error("version is missing")
	case v != version:
		return s.error("unsupported version: %d", v)
	}
	return nil
}

func (s section) error(format string, args ...any) error {
	err := fmt.Errorf(format, args...)
	if s.name != "" {
		err = fmt.Errorf("[%s] %w", s.name, err)
	}
	return invalid(s.path, err)
}

// keys returns the table's keys, sorted so that errors are deterministic.
func (s section) keys() []string {
	return slices.Sorted(maps.Keys(s.table))
}

func (s section) only(known ...string) error {
	for _, key := range s.keys() {
		if !slices.Contains(known, key) {
			return s.error("unknown key: %s", key)
		}
	}
	return nil
}

func (s section) string(key string) (string, error) {
	value, ok := s.table[key].(string)
	if !ok {
		return "", s.error("%s must be a string", key)
	}
	return value, nil
}

// checkDate refuses a key that is there but isn't a TOML date.
func (s section) checkDate(key string) error {
	switch s.table[key].(type) {
	case nil, toml.LocalDate, toml.LocalDateTime, time.Time:
		return nil
	}
	return s.error("%s must be a date", key)
}

// sub returns the table at key. The second result is false if there is none.
func (s section) sub(key string) (section, bool, error) {
	value, ok := s.table[key]
	if !ok {
		return section{}, false, nil
	}
	table, ok := value.(map[string]any)
	if !ok {
		return section{}, false, s.error("%s must be a table", key)
	}
	name := key
	if s.name != "" {
		name = s.name + "." + key
	}
	return section{path: s.path, name: name, table: table}, true, nil
}

type fileSection struct {
	key FileKey
	section
}

// files returns the [file."KEY"] tables, in the order written.
func (s section) files() ([]fileSection, error) {
	tables, ok, err := s.sub("file")
	if err != nil || !ok {
		return nil, err
	}
	keys := slices.Clone(s.order)
	for _, key := range tables.keys() {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	var out []fileSection
	for _, key := range keys {
		table, ok, err := tables.sub(key)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if key == "" {
			return nil, s.error("a file key is empty")
		}
		table.name = fmt.Sprintf("file.%q", key)
		out = append(out, fileSection{FileKey(key), table})
	}
	return out, nil
}

// fields reads the table's keys as fields with one of these roles, leaving out
// those in skip.
func (s section) fields(
	schema *Schema, roles []Role, skip ...string,
) (Fields, error) {
	out := Fields{}
	for _, name := range s.keys() {
		if slices.Contains(skip, name) {
			continue
		}
		def := schema.Field(name)
		if def == nil {
			return nil, s.error("unknown field: %s", name)
		}
		if !slices.Contains(roles, def.Role) {
			return nil, s.error("%s can't be set here", name)
		}
		value, err := def.parse(s.table[name])
		if err != nil {
			return nil, s.error("%w", err)
		}
		out[name] = value
	}
	return out, nil
}

// noFileFields refuses fields that only make sense for a single file.
func (s section) noFileFields(schema *Schema, fields Fields) error {
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if def := schema.Field(name); def != nil && def.Scope == ScopeFile {
			return s.error("%s must be set for each file", name)
		}
	}
	return nil
}
