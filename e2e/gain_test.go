//go:build testhooks

package e2e

// ReplayGain, which the music package tests in detail.

import (
	"fmt"
	"strings"
	"testing"
)

// untagged is a library with an album, "A/Name", of files without tags.
func untagged(t *testing.T, names []string, sounds []sound) library {
	t.Helper()
	l := newLibrary(t, music)
	l.add("A/Name", names, sounds)
	return l
}

// add writes an album and its lockfile.
func (l library) add(folder string, names []string, sounds []sound) {
	l.t.Helper()
	lock := "version = 1\nmetadata = \"musicbrainz:x\"\nfetched = 2026-12-24\n" +
		"[item]\nalbum = \"" + folder[2:] + "\"\nalbumartist = \"A\"\n"
	for i, name := range names {
		path := folder + "/" + name
		l.audio(path, sounds[i], i)
		lock += fmt.Sprintf("[file.\"1-%02d\"]\nname = \"%s\"\n"+
			"hash = \"%s\"\ntitle = \"%d\"\ndisc = 1\nnumber = %d\n",
			i+1, name, l.hash(path), i, i+1)
	}
	l.write(folder+"/.jeeves/lock.toml", lock)
	l.write(".jeeves/library.toml", strings.Replace(music, `file = "`,
		`file = "{{ title }}" #`, 1))
}

func TestEditMeasuresAfterSaving(t *testing.T) {
	t.Parallel()
	l := untagged(t, []string{"0.flac"}, []sound{cd})
	l.write("A/Name/.jeeves/overrides.toml", "[normalize]\ngain = \"track\"\n")
	l.fix(".")
	l.assertGains("A/Name", false, "0.flac")
	l.edited(`printf '[normalize]\ngain = "album"\n' > "$1"`,
		"--yes", "A/Name")
	l.assertGains("A/Name", true, "0.flac")
}
