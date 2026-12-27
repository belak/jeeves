package books

import (
	"maps"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

// Covers every stored field, so one left out of book fails here.
func TestBookRoundTripsThroughFields(t *testing.T) {
	fields := core.Fields{}
	for _, def := range (Kind{}).Schema().Fields {
		if !def.InFiles() {
			continue
		}
		if def.Type == core.TypeList {
			fields[def.Name] = core.List{"A", "B"}
		} else {
			fields[def.Name] = core.Text(def.Name)
		}
	}
	assert.Equal(t, fields, newBook(maps.Clone(fields)).fields())
}

func TestDefaultConfigNamesTheKind(t *testing.T) {
	assert.Contains(t, Kind{}.DefaultConfig(), `kind = "books"`)
}
