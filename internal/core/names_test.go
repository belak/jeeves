package core

import (
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// Cases from turnip's paths/testdata/render.golden.
func TestSafeMatchesTurnip(t *testing.T) {
	for _, c := range []struct{ name, want string }{
		{"Don\u2019t \u2018Quote\u2019 Me", "Don't 'Quote' Me"},
		{"Say \u201cHello\u201d", "Say 'Hello'"},
		{"The Fed Hop :: Extras", "The Fed Hop - Extras"},
		{"Op. 67: I. Allegro", "Op. 67 - I. Allegro"},
		{"Op. 67 : II. Andante", "Op. 67 - II. Andante"},
		{"Time:Out", "Time - Out"},
		{"What? <Why> *Who* |Pipe|", "What Why Who Pipe"},
		{`A "Straight" Quote`, "A 'Straight' Quote"},
		{`AC/DC \ Back`, "AC-DC - Back"},
		{".Hidden", "Hidden"},
		{"Trailing.", "Trailing"},
		{"Tab\there\u0001", "Tab here"},
		{"Trailing Space   ", "Trailing Space"},
		{"   Leading Space", "Leading Space"},
		{"-Dash", "_Dash"},
		{"...And Justice for All", "And Justice for All"},
		{"*NSYNC", "NSYNC"},
		{"Harry Connick, Jr.", "Harry Connick, Jr"},
		{"Love / Hate", "Love - Hate"},
		{"A * B", "A B"},
		{"Cafe\u0301", "Caf\u00e9"},
		{"???", "_"},
		{"..", "_"},
	} {
		assert.Equal(t, c.want, safe(c.name), "%q", c.name)
	}
}

func TestNamesNeverHaveWhatFATForbids(t *testing.T) {
	forbidden := `"*/:<>?\|`
	for r := range rune(0x20) {
		forbidden += string(r)
	}
	for _, c := range forbidden {
		for _, name := range []string{
			string(c), "a" + string(c) + "b", "a " + string(c), "a." + string(c),
		} {
			for _, ascii := range []bool{false, true} {
				got, err := checked(name, "", ascii)
				assert.NoError(t, err)
				assert.False(t, strings.ContainsAny(got, forbidden) ||
					strings.HasSuffix(got, ".") || strings.HasSuffix(got, " "),
					"%q gives %q", name, got)
			}
		}
	}
}

// Turnip's patterns only match ASCII spaces.
func TestUnicodeSpacesAreKept(t *testing.T) {
	for _, c := range []struct{ name, want, ascii string }{
		{"Wide\u3000Space", "Wide\u3000Space", "Wide Space"},
		{"\u3000Lead", "\u3000Lead", "Lead"},
		{"Trail\u3000", "Trail\u3000", "Trail"},
		{"Trail.\u00a0", "Trail.\u00a0", "Trail"},
		{"A\u00a0: B", "A\u00a0 - B", "A - B"},
		{"A\u2009/\u2009B", "A\u2009-\u2009B", "A - B"},
		{"Two\u3000\u3000Wide", "Two\u3000\u3000Wide", "Two Wide"},
		{"Tab\t\u000b\u000c\r\nEnd", "Tab End", "Tab End"},
		{"A\u000bB", "AB", "AB"},
	} {
		got, err := checked(c.name, "", false)
		assert.NoError(t, err)
		assert.Equal(t, c.want, got, "%q", c.name)
		got, err = checked(c.name, "", true)
		assert.NoError(t, err)
		assert.Equal(t, c.ascii, got, "%q", c.name)
	}
}

// Cases from turnip's TestASCII.
func TestASCIIMatchesTurnip(t *testing.T) {
	for _, c := range []struct{ name, want string }{
		{"Sigur Rós", "Sigur Ros"},
		{"Ágætis byrjun", "Agaetis byrjun"},
		{"Straße ½", "Strasse 1-2"},
		{"\u271d", "Cross"},
		{"\u271d (2007)", "Cross (2007)"},
		{"I \u2764 NY", "I Heart NY"},
		{"I\u2764NY", "I Heart NY"},
		{"I \u2764\ufe0f NY", "I Heart NY"},
		{"(\u271d)", "(Cross)"},
		{"\u2764\u00e9", "Heart e"},
		{"\u2764\u00b2", "Heart2"},
		{"\u2605", "_"},
		{"?", "_"},
	} {
		got, err := checked(c.name, "", true)
		assert.NoError(t, err)
		assert.Equal(t, c.want, got, "%q", c.name)
	}
}

func TestLengthLimitCountsTheExtension(t *testing.T) {
	_, err := checked(strings.Repeat("a", 195), ".flac", false)
	assert.NoError(t, err)
	_, err = checked(strings.Repeat("a", 196), ".flac", false)
	assert.Error(t, err)
	_, err = checked(strings.Repeat("\u00e9", 98), ".flac", false)
	assert.Error(t, err)
}

func TestFoldMatchesWhatFilesystemsConfuse(t *testing.T) {
	assert.Equal(t, fold("Intro"), fold("INTRO"))
	assert.Equal(t, fold("Stra\u00dfe"), fold("STRASSE"))
	assert.Equal(t, fold("Cafe\u0301"), fold("CAF\u00c9"))
	assert.NotEqual(t, fold("Intro"), fold("Outro"))
}

var testSchema = &Schema{Fields: []FieldDef{
	{Name: "album", Type: TypeText, Scope: ScopeItem},
	{Name: "title", Type: TypeText, Scope: ScopeFile},
	{Name: "number", Type: TypeInt, Scope: ScopeFile},
	{Name: "gain", Type: TypeText, Scope: ScopeFile, Role: RoleMeasured},
	{Name: "credit", Type: TypeList, Scope: ScopeFile, Role: RoleSource},
	{Name: "room", Role: RoleUnwritten},
}}

func TestTemplatesAllowOnlyIfPadAndJoin(t *testing.T) {
	for _, source := range []string{
		"{{ album }}{# a comment #}",
		"{% if album and not title or number > 1 %}a{% elif album ~ 'x' == 'y' %}b{% else %}c{% endif %}",
		"{% if album not in ['a', title] %}{{ number | pad(3) }}{% endif %}",
		"{{ room }}", "{{ album | join(', ') }}{% if true or false or none %}{% endif %}",
	} {
		_, err := compile(source, testSchema, false)
		assert.NoError(t, err, "%s", source)
	}
	for _, source := range []string{
		"{% set a = album %}", "{% for a in album %}{% endfor %}",
		"{% raw %}{% endraw %}", "{% include 'x' %}",
		"{% if album %}{% set a = 1 %}{% endif %}",
		"{{ album | upper }}", "{{ album | pad }}", "{{ album | pad(album) }}",
		"{{ album | pad(2, x=1) }}", "{{ album | join(1, 2) }}",
		"{% if album is defined %}{% endif %}", "{% if number is odd %}{% endif %}",
		"{{ album.upper() }}", "{{ range(3) }}", "{{ album.x }}", "{{ album[0] }}",
		"{{ album[0:1] }}", "{{ number + 1 }}", "{{ -number }}",
		"{{ album if title }}", "{{ {'a': 1} }}", "{{ 1.5 }}", "{% if %}{% endif %}",
		"{{ album", "{% if album %}",
		// Measured and source fields can't be used in names.
		"{{ gain }}", "{{ credit }}", "{{ self }}",
	} {
		_, err := compile(source, testSchema, false)
		assert.Error(t, err, "%s", source)
	}
}

func TestBadTemplatesSayWhatIsWrong(t *testing.T) {
	const good = "{{ album }}"
	for _, c := range []struct{ folder, file, want string }{
		{"{{ albun }}", good, "path 1 template: unknown field: albun"},
		{"{{ title }}", good, "can't name a folder"},
		{"{{ album", good, "path 1 template: "},
		{good, "{{ album", "file template: "},
		{good, "{% if album %}{{ x }}{% endif %}", "unknown field: x"},
		{good, "{% set a = 1 %}", "'set' not found"},
		{good, "{% for a in album %}{% endfor %}", "'for' not found"},
		{good, "{{ album | upper }}", "unknown filter: upper"},
		{good, "{% if album is defined %}{% endif %}", "defined"},
	} {
		_, err := newNames([]string{c.folder}, c.file, false, testSchema)
		assert.Error(t, err, "%s, %s", c.folder, c.file)
		assert.Contains(t, err.Error(), c.want, "%s, %s", c.folder, c.file)
	}
}

func TestMissingFieldsAreEmpty(t *testing.T) {
	for source, want := range map[string]string{
		"{% if number %}y{% else %}n{% endif %}":               "n",
		"{% if number > 1 %}y{% else %}n{% endif %}":           "n",
		"{% if album == 'x' %}y{% else %}n{% endif %}":         "n",
		"{% if album in ['x'] %}y{% else %}n{% endif %}":       "n",
		"{% if not album %}y{% endif %}":                       "y",
		"[{{ number }}{{ number | pad(2) }}{{ title }}]":       "[]",
		"[{{ album | join(', ') }}{{ number ~ title }}]":       "[]",
		"{% if true and not false and not none %}y{% endif %}": "y",
		"a & <b>": "a & <b>",
	} {
		compiled, err := compile(source, testSchema, false)
		assert.NoError(t, err, "%s", source)
		got, err := compiled.render(testSchema, Fields{}, nil)
		assert.NoError(t, err, "%s", source)
		assert.Equal(t, want, got, "%s", source)
	}
}

func TestUnknownFieldsAreFoundInEveryBranch(t *testing.T) {
	for _, source := range []string{
		"{% if album %}{{ x }}{% endif %}",
		"{% if album %}{% elif x %}{% endif %}",
		"{% if album %}{% elif title %}{{ x }}{% endif %}",
		"{% if album %}{% else %}{% if x %}{% endif %}{% endif %}",
		"{% if album == x %}{% endif %}", "{% if x < album %}{% endif %}",
		"{% if album in x %}{% endif %}", "{% if x in album %}{% endif %}",
		"{% if album in [x] %}{% endif %}", "{% if album not in [x] %}{% endif %}",
		"{% if not x %}{% endif %}", "{{ album ~ x }}", "{{ album and x }}",
		"{{ x | pad(2) }}", "{{ album | join(x) }}", "{{ album | pad(x) }}",
		"{{ album | join(d=x) }}", "{% if x is defined %}{% endif %}",
		"{% if album is sameas x %}{% endif %}", "{{ x | upper }}",
		"{{ album | upper(x) }}", "{{ x if album else title }}",
		"{{ album if x else title }}", "{{ album if title else x }}",
		"{{ x.y }}", "{{ x[0] }}", "{{ album[x] }}",
	} {
		_, err := compile(source, testSchema, false)
		assert.Error(t, err, "%s", source)
		assert.Contains(t, err.Error(), "unknown field: x", "%s", source)
	}
}

func TestElseMustBeTheLastBranch(t *testing.T) {
	for _, source := range []string{
		"{% if album %}a{% else %}b{% elif title %}c{% endif %}",
		"{% if album %}a{% else %}b{% else %}c{% endif %}",
		"{% if album %}{% elif title %}{% else %}{% elif title %}{% endif %}",
		"{% if album %}{% if title %}{% else %}{% else %}{% endif %}{% endif %}",
		"{% if album %}{% else %}{% if title %}{% endif %}{% else %}{% endif %}",
	} {
		_, err := compile(source, testSchema, false)
		assert.Error(t, err, "%s", source)
		if err != nil {
			assert.Contains(t, err.Error(), "`else`", "%s", source)
		}
	}
	for _, source := range []string{
		"{% if album %}a{% endif %}",
		"{% if album %}a{% else %}b{% endif %}",
		"{% if album %}a{% elif title %}b{% elif title %}c{% endif %}",
		"{% if album %}a{% elif title %}b{% else %}c{% endif %}",
	} {
		_, err := compile(source, testSchema, false)
		assert.NoError(t, err, "%s", source)
	}
}
