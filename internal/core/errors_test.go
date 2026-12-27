package core

import (
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestTextCantBeReordered(t *testing.T) {
	t.Parallel()
	for _, c := range "\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069" {
		assert.NotContains(t, Escape("a"+string(c)+"b"), string(c), "%U", c)
	}
	assert.Equal(t, `a\u{202e}b`, Escape("a\u202eb"))
	// Others are part of a name, as in an emoji.
	assert.Equal(t, "a\u200db", Escape("a\u200db"))
}
