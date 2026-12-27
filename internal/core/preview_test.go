package core

import (
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestImagesFitTheScreen(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		rows, columns, width, height, want int
	}{
		{24, 80, 480, 480, 12},
		{60, 200, 300, 480, 12},
		// As wide as it may be.
		{24, 80, 480, 240, 10},
		{24, 80, 480, 48, 2},
		{24, 80, 480, 1, 0},
		{24, 80, 1, 480, 12},
		{10, 80, 480, 480, 5},
		// The indent takes some of the width.
		{24, 44, 480, 240, 10},
		{24, 43, 480, 240, 9},
		{24, 10, 480, 480, 3},
		{24, 4, 480, 480, 0},
		{24, 3, 480, 480, 0},
		{1, 80, 480, 480, 0},
	} {
		p := Previews{Rows: c.rows, Columns: c.columns}
		assert.Equal(t, c.want, p.fit(c.width, c.height), "%+v", c)
	}
}
