package core

import (
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

var testReferences = []reference{
	{[]string{"item"}, "the whole item", []string{`genre = ""   # not set`}},
	{[]string{"file", "1-01"}, "One", []string{`title = "One"   # from x`}},
	{[]string{"file", "1-02"}, "Two\n#", []string{`title = "Two"   # from x`}},
}

func TestSavingWithoutChangesGivesTheSameText(t *testing.T) {
	for _, text := range []string{
		"",
		"# mine\n",
		"#=== mine ===\n",
		"\n\n# mine\n\n\n[item]\n\ngenre = \"Jazz\"\n\n\n",
		"\nitem.genre = \"Jazz\"\n\n",
		"# mine\n[item]   # album\ngenre = \"Jazz\"\n\n# why\n" +
			"[file.\"1-02\"]\ntitle = \"2\"\n",
		"item.genre = \"Jazz\"\nfile.\"1-01\".title = \"1\"\n",
		"[file.\"1-01\".path]\ntitle = \"1\"\n",
		"[item.path]\ngenre = \"J\"\n",
		"[file]\n\"1-01\" = { title = \"1\" }\n",
		"[file.\"1-01\"]\r\nlyrics = \"\"\"\r\n[item]\r\n#= not ours\r\n" +
			"[a]   #= b\r\n\"\"\"\r\n",
		"[file.\"1-01\"]\ncomposer = [\n  '''\n#= not ours\n''',\n]\n",
		// What comes after a long literal string is where it seems to be.
		"[file.\"1-01\"]\nlyrics = '''\n#= a\nb\nc\n'''\n[file.\"1-02\"]\n" +
			"title = \"2\"\n",
	} {
		shown, err := addReferences([]byte(text), testReferences)
		assert.NoError(t, err)
		assert.Contains(t, string(shown), `title = "Two"`, "%s", shown)
		assert.NotContains(t, string(shown), "#=\n")
		got, err := removeReferences(shown)
		assert.NoError(t, err)
		assert.Equal(t, text, string(got), "%s", shown)
	}
}

func TestReferencesGoBelowTheirTable(t *testing.T) {
	shown, err := addReferences(
		[]byte("[file.\"1-01\"]\ncomposer = \"X\""), testReferences)
	assert.NoError(t, err)
	got, ok := strings.CutPrefix(string(shown), editHelp+"\n")
	assert.True(t, ok)
	assert.Equal(t, "[file.\"1-01\"]\n#= title = \"One\"   # from x\n"+
		"composer = \"X\"\n"+
		"\n[item]   #= the whole item\n#= genre = \"\"   # not set\n"+
		"\n[file.'1-02']   #= Two #\n#= title = \"Two\"   # from x\n", got)
}

// Its [item] is added like any other, and both can be used.
func TestATableBesideItsPathTable(t *testing.T) {
	text := "[item.path]\ngenre = \"J\"\n"
	shown, err := addReferences([]byte(text), testReferences)
	assert.NoError(t, err)
	assert.Contains(t, string(shown), "\n[item]   #= the whole item\n")
	saved := strings.Replace(string(shown),
		`#= genre = ""   # not set`, `genre = "Jazz"`, 1)
	got, err := removeReferences([]byte(saved))
	assert.NoError(t, err)
	assert.Equal(t, text+"\n[item]   # the whole item\ngenre = \"Jazz\"\n",
		string(got))
	parsed, err := readOverrides("", got, lock{}, &Schema{Fields: []FieldDef{
		{Name: "genre", Scope: ScopeItem}}})
	assert.NoError(t, err)
	assert.Equal(t, Fields{"genre": Text("Jazz")}, parsed.item)
	assert.Equal(t, Fields{"genre": Text("J")}, parsed.names.item)
}

func TestAUsedTableIsKept(t *testing.T) {
	shown, err := addReferences(nil, testReferences)
	assert.NoError(t, err)
	saved := strings.NewReplacer(
		`#= genre = ""   # not set`, `genre = "Jazz"`,
		`#= title = "Two"   # from x`, `title = "2"`,
	).Replace(string(shown))
	got, err := removeReferences([]byte(saved))
	assert.NoError(t, err)
	assert.Equal(t, "[item]   # the whole item\ngenre = \"Jazz\"\n\n"+
		"[file.'1-02']   # Two #\ntitle = \"2\"\n", string(got))
}

func TestRemovingKeepsTheRest(t *testing.T) {
	text := []byte("# mine\n[file.\"1-01\"]\ntitle = \"1\"\n\n# loose\n\n" +
		"[file.\"1-01\".path]\ntitle = \"x\"\n\n" +
		"# two\n[file.\"1-02\"]   # Two\n# why\ntitle = \"2\"\n" +
		"composer = \"C\"  # sure\n")
	got, err := removeKeys(text, "file", "1-01")
	assert.NoError(t, err)
	assert.Equal(t, "# mine\n\n# loose\n\n# two\n[file.1-02]  # Two\n\n"+
		"# why\ntitle = \"2\"\ncomposer = \"C\"  # sure\n", string(got))
	got, err = removeKeys(text, "file", "1-02", "title")
	assert.NoError(t, err)
	assert.Contains(t, string(got), "# Two\ncomposer = \"C\"  # sure\n")

	// Nothing to remove leaves it as it was.
	got, err = removeKeys(text, "item", "genre")
	assert.NoError(t, err)
	assert.Equal(t, string(text), string(got))

	for _, inline := range []string{
		"[file.\"1-01\"]\r\ntitle = \"1\"\r\n[file.\"1-02\"]\r\ntitle = \"2\"",
		"file = { \"1-01\" = { title = \"1\" }, \"1-02\" = { title = \"2\" } }\n",
		"file.\"1-01\".title = \"1\"\nfile.\"1-02\".title = \"2\"\n",
		"[file]\n\"1-01\" = { title = \"1\" }\n\"1-02\" = { title = \"2\" }\n",
	} {
		got, err := removeKeys([]byte(inline), "file", "1-01")
		assert.NoError(t, err)
		assert.NotContains(t, string(got), "1-01")
		assert.Contains(t, string(got), "1-02")
	}
}
