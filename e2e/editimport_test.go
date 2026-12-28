//go:build testhooks

package e2e

// Edits overrides from the review of an import, in a terminal and with a script
// as the editor.

import (
	"testing"
)

const (
	jazz    = "[item]   # the whole item\ngenre = \"Jazz\"\n"
	tooLong = "bytes, over the limit of 200"
)

var importAsking = []string{"import", "--metadata", releaseID, "../rip"}

func plainRip(t *testing.T) library {
	t.Helper()
	l := newLibrary(t, music)
	l.flac("../rip/1-01 a.flac", 1, nil)
	l.flac("../rip/1-02 b.flac", 2, nil)
	l.flac("../rip/2-01 c.flac", 3, nil)
	l.temporary()
	return l
}
