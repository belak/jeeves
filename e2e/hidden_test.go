//go:build testhooks

package e2e

// The hidden track before the first one, which is number 0.

import (
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestAnMP3OfAHiddenTrackGetsNumberZero(t *testing.T) {
	t.Parallel()
	// A title that looks like the frame that holds the number.
	for _, title := range []string{"Secret", "TRCK\x01\x01\x02\x03" + "1"} {
		l, s := newLibrary(t, music), newServer(t)
		l.mp3("../rip/00. hidden.mp3", 1)
		l.mp3("../rip/01. a.mp3", 2)
		l.mp3("../rip/02. b.mp3", 3)
		quoted := strings.NewReplacer(
			"\x01", `\u0001`, "\x02", `\u0002`, "\x03", `\u0003`,
		).Replace(title)
		s.set(otherID, strings.Replace(otherRelease(), `"tracks": [`,
			`"pregap": {"id": "ot-0", "position": 0, "title": "`+quoted+
				`", "length": 100, "recording": {"id": "rec-0"}},
			"tracks": [`, 1))
		s.run(l, caaImport...)
		name := caaItem + "/00. "
		if title == "Secret" {
			name += "Secret.mp3"
		} else {
			found := 0
			for _, file := range l.contents() {
				if strings.Contains(file, "/00. ") {
					name, found = file, found+1
				}
			}
			assert.Equal(t, 1, found)
		}
		tags := l.taglib("tags", name)
		assert.SliceContains(t, tags, "TRACKNUMBER=0")
		l.assertSettled()
	}
}
