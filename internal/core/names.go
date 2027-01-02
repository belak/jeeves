package core

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	anyascii "github.com/anyascii/go"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// The longest name, in bytes, and the longest path below the library root, in
// characters. Both count the extension.
const (
	maxNameBytes = 200
	maxPathChars = 240
)

// names are a library's compiled name templates.
type names struct {
	schema  *Schema
	folders []*template
	file    *template
	ascii   bool
}

func newNames(
	folders []string, file string, ascii bool, schema *Schema,
) (*names, error) {
	out := &names{schema: schema, ascii: ascii}
	for i, source := range folders {
		t, err := compile(source, schema, true)
		if err != nil {
			return nil, fmt.Errorf("path %d template: %w", i+1, err)
		}
		out.folders = append(out.folders, t)
	}
	t, err := compile(file, schema, false)
	if err != nil {
		return nil, fmt.Errorf("file template: %w", err)
	}
	out.file = t
	return out, nil
}

// apply sets the item's folder and its files' names from their fields, with
// overrides replacing what the templates see. Files keep their extension.
func (n *names) apply(item *Item, o nameOverrides) error {
	extensions := make([]string, len(item.Files))
	for i, file := range item.Files {
		extensions[i] = extension(file.Name)
	}
	return n.applyWith(item, o, extensions)
}

// applyWith is apply with other extensions, in the order of the files.
func (n *names) applyWith(
	item *Item, o nameOverrides, extensions []string,
) error {
	path := ""
	for i, t := range n.folders {
		rendered, err := t.render(n.schema, item.Fields, o.item)
		if err != nil {
			return fmt.Errorf("path %d template: %w", i+1, err)
		}
		name, err := checked(rendered, "", n.ascii)
		if err != nil {
			return err
		}
		path = filepath.Join(path, name)
	}

	rendered := make([]string, len(item.Files))
	seen := map[string]FileKey{}
	for i, file := range item.Files {
		fields := Fields{}
		maps.Copy(fields, item.Fields)
		maps.Copy(fields, file.Fields)
		seenAs := Fields{}
		maps.Copy(seenAs, o.item)
		maps.Copy(seenAs, o.files[file.Key])

		name, err := n.file.render(n.schema, fields, seenAs)
		if err != nil {
			return fmt.Errorf("%s: file template: %w", file.Key, err)
		}
		name, err = checked(name, extensions[i], n.ascii)
		if err != nil {
			return fmt.Errorf("%s: %w", file.Key, err)
		}
		if other, ok := seen[fold(name)]; ok {
			return fmt.Errorf("%s and %s would both be named %s",
				other, file.Key, name)
		}
		seen[fold(name)] = file.Key
		full := filepath.Join(path, name)
		if chars := utf8.RuneCountInString(full); chars > maxPathChars {
			return fmt.Errorf("path is %d characters, over the limit of %d: %s",
				chars, maxPathChars, full)
		}
		rendered[i] = name
	}

	item.Path = path
	for i := range item.Files {
		item.Files[i].Name = rendered[i]
	}
	return nil
}

// extension is a file's extension with its dot, in lower case.
func extension(name string) string {
	ext := filepath.Ext(name)
	if ext == name {
		return "" // a hidden file without one
	}
	return strings.ToLower(ext)
}

// checked makes one rendered name safe, adds the extension, and checks the
// length.
func checked(rendered, ext string, ascii bool) (string, error) {
	if rendered == "" {
		return "", errors.New("name is empty")
	}
	if ascii {
		rendered = toASCII(rendered)
	}
	name := safe(rendered) + ext
	if len(name) > maxNameBytes {
		return "", fmt.Errorf("name is %d bytes, over the limit of %d: %s",
			len(name), maxNameBytes, name)
	}
	return name, nil
}

// replacements are turnip's, in order. They drop or soften what Windows and
// SMB refuse, and avoid hidden files and leading dashes. \s is only
// [\t\n\f\r ], so other spaces stay as they are.
var replacements = []struct {
	pattern *regexp.Regexp
	with    string
}{
	{regexp.MustCompile(`[\x{2018}\x{2019}]`), "'"},
	{regexp.MustCompile(`[\x{201c}\x{201d}"]`), "'"},
	{regexp.MustCompile(`\s+`), " "},
	{regexp.MustCompile(`\s*::?\s*`), " - "},
	{regexp.MustCompile(`\s+[\\/]\s+`), " - "},
	{regexp.MustCompile(`[\\/]`), "-"},
	{regexp.MustCompile(`[<>?*|\x00-\x1f]`), ""},
	{regexp.MustCompile(` {2,}`), " "},
	{regexp.MustCompile(`^[\s.]+`), ""},
	{regexp.MustCompile(`[\s.]+$`), ""},
	{regexp.MustCompile(`^-`), "_"},
}

func safe(name string) string {
	for _, r := range replacements {
		name = r.pattern.ReplaceAllLiteralString(name, r.with)
	}
	if name == "" {
		return "_"
	}
	return norm.NFC.String(name)
}

// alphanumeric is narrower than unicode.IsNumber, which has "½" too.
var alphanumeric = regexp.MustCompile(`^[\p{L}\p{Nd}]`)

// toASCII spells a name in ASCII, as in "Agaetis" for "Ágætis". A symbol
// becomes its name, set apart from the letters beside it: "I❤NY" is
// "I Heart NY".
func toASCII(name string) string {
	var out []byte
	for i, c := range name {
		ascii := anyascii.TransliterateRune(c)
		symbol, ok := strings.CutPrefix(ascii, ":")
		if ok {
			symbol, ok = strings.CutSuffix(symbol, ":")
		}
		if !ok || symbol == "" || strings.ContainsAny(symbol, ": ") {
			out = append(out, ascii...)
			continue
		}
		if len(out) > 0 && alphanumeric.Match(out[len(out)-1:]) {
			out = append(out, ' ')
		}
		for j, word := range strings.Split(symbol, "_") {
			if j > 0 {
				out = append(out, ' ')
			}
			first := min(len(word), 1)
			out = append(out, strings.ToUpper(word[:first])...)
			out = append(out, word[first:]...)
		}
		if alphanumeric.MatchString(name[i+utf8.RuneLen(c):]) {
			out = append(out, ' ')
		}
	}
	return string(out)
}

// fold returns a form in which names that some filesystems treat as the same
// are equal, such as "ß" and "SS".
func fold(name string) string {
	return cases.Fold().String(norm.NFC.String(name))
}
