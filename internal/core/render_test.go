package core

import (
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// Bookkeeping is only shown if a value would be lost, which a copy of the
// same one isn't.
func TestCopiesOfAValueAreNotLost(t *testing.T) {
	schema := &Schema{Fields: []FieldDef{
		{Name: "id", Type: TypeText, Scope: ScopeFile, Detail: true},
		{Name: "gain", Type: TypeText, Scope: ScopeFile, Role: RoleMeasured,
			Detail: true},
	}}
	for _, c := range []struct {
		field  string
		before List
		after  Text
		shown  bool
	}{
		{"id", List{"A", "A"}, "A", false},
		{"id", List{"A", "A"}, "B", false},
		{"id", List{"A", "B"}, "A", true},
		{"id", List{"A", "A", "B"}, "A", true},
		{"gain", List{"-1 dB", "-1 dB"}, "-2 dB", false},
		{"gain", List{"-1 dB", "-3 dB"}, "-2 dB", true},
	} {
		change := Set{File: "1", Field: c.field, Before: c.before, After: c.after}
		out := Render(schema, "item", []Change{change}, nil, false)
		assert.NotEqual(t, c.shown, contains(out, "not shown"), "%s", out)
		assert.Equal(t, c.shown, contains(out, c.field), "%s", out)
	}
}

func TestControlCharactersAreEscaped(t *testing.T) {
	assert.Equal(t, `a\u{1b}[31mb`, Printable("a\x1b[31mb"))
	assert.Equal(t, "one\n      two", Printable("one\ntwo"))
	assert.Equal(t, `\t\r\u{0}\u{9b}`, Printable("\t\r\x00\u009b"))
}

func TestRenderingGroupsFiles(t *testing.T) {
	out := Render(testSchema, "a\nb", []Change{
		Set{File: "1", Field: "title", After: Text("x")},
		Set{File: "2", Field: "title", After: Text("x")},
		Set{Field: "album", Before: List{"a", "b"}},
		Drop{File: "1\x07", Name: "K\x1b", Value: Text("v\nw")},
		Rename{File: "1", From: "a", To: "b"},
		Rename{From: "c", To: "d"},
	}, nil, false)
	assert.Equal(t, `a
      b
  album:
    - a
    - b
  folder:
    - c
    + d
  1, 2 title:
    + x
  1\u{7} K\u{1b}:
    - v
      w
  1 filename:
    - a
    + b

6 changes
`, out)
}

func contains(s, part string) bool { return strings.Contains(s, part) }
