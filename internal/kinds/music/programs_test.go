//go:build testhooks

package music_test

// Programs that are missing, fail, or don't do what they should. These tests
// can't be parallel, since they replace programs of the whole process.

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/audiotest"
)

// fakes names the folder for programs that replace others.
const fakes = "FAKE_PROGRAMS"

// replace puts a program that runs these shell commands before the real one,
// or hides that if there are none. Nothing is cached yet.
func replace(t *testing.T, program, commands string) {
	t.Helper()
	if commands == "" {
		folder := t.TempDir()
		for _, other := range []string{"flac", "lame", "metaflac", "rsgain"} {
			if real, err := exec.LookPath(other); other != program {
				assert.NoError(t, err)
				assert.NoError(t, os.Symlink(real, filepath.Join(folder, other)))
			}
		}
		t.Setenv("PATH", folder)
	} else {
		// The first run of a new script is slow on macOS, so there is only one
		// for each program.
		folder := filepath.Join(os.Getenv(fakes), program)
		assert.NoError(t, os.MkdirAll(folder, 0o755))
		stub := filepath.Join(folder, program)
		if _, err := os.Stat(stub); err != nil {
			assert.NoError(t, os.WriteFile(stub,
				[]byte("#!/bin/sh\neval \"$FAKE_PROGRAM\"\n"), 0o755))
		}
		t.Setenv("FAKE_PROGRAM", commands)
		t.Setenv("PATH", folder+":"+os.Getenv("PATH"))
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
}

func TestProgramsThatDoNotWork(t *testing.T) {
	metaflac, err := exec.LookPath("metaflac")
	assert.NoError(t, err)
	flacPath, err := exec.LookPath("flac")
	assert.NoError(t, err)
	// The last argument is the file.
	const file = `for f; do :; done; `
	const size = `$(($(wc -c < "$f")`
	const header = `printf 'Filename\tLoudness (LUFS)\tGain (dB)\tPeak\t\n'; `
	const row = `printf '%s\t-12\t-6\t0.5\n' `
	const unexpected = "rsgain printed something unexpected"

	// What each needs a program for.
	retag := func(t *testing.T) library {
		l := duo(t)
		l.override(jazz)
		return l
	}
	decode := func(t *testing.T) library {
		l := duo(t)
		l.write(oneFLAC, withoutMD5(l.read(oneFLAC)))
		return l
	}
	measure := func(t *testing.T) library {
		l := newLibrary(t)
		l.album(flac(t, 1), flac(t, 2))
		return l
	}
	check := func(t *testing.T) library {
		l := duo(t)
		l.write(oneFLAC, l.read(oneFLAC)+audiotest.ID3v1("x"))
		return l
	}
	// Only the second flac, which encodes what the first one decoded.
	encoder := func(commands string) string {
		return `case "$*" in *--decode*) exec ` + flacPath + ` "$@";; esac; ` +
			commands
	}
	for name, c := range map[string]struct {
		prepare                 func(*testing.T) library
		program, commands, want string
	}{
		"metaflac missing": {retag, "metaflac", "", "can't run metaflac: "},
		"metaflac failing": {retag, "metaflac", "echo oh no >&2; exit 3",
			"metaflac failed: exit status 3: oh no"},
		"metaflac killed while it writes": {retag, "metaflac",
			file + `printf fLaC > "$f"; kill -9 $$`,
			"metaflac was stopped: signal: killed"},
		"metaflac idle": {retag, "metaflac", "exit 0",
			"didn't read back as written"},
		"metaflac damaging the audio": {retag, "metaflac",
			metaflac + ` "$@" || exit; ` + file + `printf '\377\377\377' | ` +
				`dd of="$f" bs=1 conv=notrunc seek=` + size + `-20)) 2>/dev/null`,
			"writing tags changed the audio"},
		"metaflac cutting the audio": {retag, "metaflac",
			metaflac + ` "$@" || exit; ` + file + `head -c ` + size +
				`-1)) "$f" > "$f.t" && cat "$f.t" > "$f" && rm "$f.t"`,
			"writing tags changed the audio"},

		"flac missing": {decode, "flac", "", "can't run flac: "},
		"flac failing": {decode, "flac", "echo oh no >&2; exit 3",
			"flac failed: exit status 3: oh no"},
		"flac killed": {decode, "flac", "kill -9 $$",
			"flac was stopped: signal: killed"},
		"flac printing nonsense": {decode, "flac", "echo nonsense",
			"what flac decoded can't be read"},
		"flac killed when encoding": {decode, "flac",
			encoder("kill -9 $$"), "flac was stopped"},
		"flac failing when encoding": {decode, "flac",
			encoder("exit 1"), "flac failed"},
		"flac idle when encoding": {decode, "flac",
			encoder("exit 0"), "what flac decoded can't be read"},

		"rsgain missing": {measure, "rsgain", "", "can't run rsgain: "},
		"rsgain failing": {measure, "rsgain", "echo oh no >&2; exit 3",
			"rsgain failed: exit status 3: oh no"},
		"rsgain killed":   {measure, "rsgain", "kill -9 $$", "rsgain was stopped"},
		"rsgain silent":   {measure, "rsgain", "exit 0", unexpected},
		"rsgain nonsense": {measure, "rsgain", "echo nonsense", unexpected},
		"rsgain leaving out a file": {measure, "rsgain",
			header + row + "Album", "couldn't measure it"},
		"rsgain leaving out the album": {measure, "rsgain",
			header + row + "0.flac; " + row + "1.flac", unexpected},
		"rsgain with a gain that is no number": {measure, "rsgain",
			header + `printf '0.flac\t-1\tnan\t0.5\n` +
				`1.flac\t-1\t1\t0.5\nAlbum\t-1\t1\t0.5\n'`, unexpected},
	} {
		t.Run(name, func(t *testing.T) {
			shortOnly(t, name, "metaflac failing", "metaflac damaging the audio",
				"flac printing nonsense", "rsgain nonsense")
			l := c.prepare(t)
			// The cover check of a settled item needs none of them.
			replace(t, c.program, c.commands)
			l.assertRefused(c.want)
		})
	}

	// Removing an ID3v1 tag is checked with flac, which nothing else needs once
	// the audio is measured.
	l := check(t)
	assert.NotEqual(t, "", l.review())
	cache := os.Getenv("XDG_CACHE_HOME")
	t.Run("flac missing for a check", func(t *testing.T) {
		replace(t, "flac", "")
		t.Setenv("XDG_CACHE_HOME", cache)
		l.assertRefused("can't run flac: ")
	})

	// Nothing that is cached needs a program.
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	l = measure(t)
	l.fix()
	t.Setenv("PATH", t.TempDir())
	l.assertSettled()
}

// shortOnly skips a case in short runs, unless it is one that shows a rule.
func shortOnly(t *testing.T, name string, kept ...string) {
	t.Helper()
	if testing.Short() && !slices.Contains(kept, name) {
		t.Skip("one case for each rule")
	}
}

func TestImportingWithoutWorkingPrograms(t *testing.T) {
	real, err := exec.LookPath("flac")
	assert.NoError(t, err)
	folder := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(folder, name)
		assert.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}
	other := write("other.flac", flac(t, 8))
	// The same samples, played faster.
	faster := write("faster.flac", raw(t, cd.Data(1), 48_000))
	mp3s := func(t *testing.T) library {
		l := newLibrary(t)
		l.write("../rip/1.mp3", mp3(t, 1))
		name(t, l.path("../rip/1.mp3"), 1)
		return l
	}
	wav := func(t *testing.T) library {
		l := newLibrary(t)
		l.write("../rip/1.wav", encoded(t, "wav", cd, 1))
		name(t, l.path("../rip/1.wav"), 1)
		return l
	}
	flacs := func(t *testing.T) library {
		l := newLibrary(t)
		l.write("../rip/1.flac", encoded(t, "flac", cd, 1))
		name(t, l.path("../rip/1.flac"), 1)
		return l
	}
	// Only what encodes is replaced, with the output in $to.
	encoder := func(commands string) string {
		return `for a; do if [ "$p" = -o ]; then to=$a; fi; p=$a; done
case " $* " in *" -8 "*) ;; *) exec ` + real + ` "$@";; esac
whole() { ` + real + ` "$@" || exit 1; }
` + commands
	}
	for name, c := range map[string]struct {
		prepare                 func(*testing.T) library
		program, commands, want string
	}{
		"lame missing": {mp3s, "lame", "", "can't run lame: "},
		"lame failing": {mp3s, "lame", "echo oh no >&2; exit 3",
			"lame failed: exit status 3: oh no"},
		"flac missing":   {wav, "flac", "", "can't run flac: "},
		"rsgain missing": {wav, "rsgain", "", "can't run rsgain: "},
		"flac failing": {flacs, "flac", encoder(`echo no space >&2; exit 1`),
			"flac failed"},
		"flac killed": {flacs, "flac", encoder(`printf x > "$to"; kill -9 $$`),
			"flac was stopped"},
		"flac idle":  {flacs, "flac", encoder(`exit 0`), "1.flac: "},
		"flac empty": {flacs, "flac", encoder(`: > "$to"`), "1.flac: "},
		"flac cut": {flacs, "flac", encoder(
			`whole "$@"; head -c 20000 "$to" > "$to.t"; mv "$to.t" "$to"`),
			"damaged"},
		"flac with other audio": {flacs, "flac",
			encoder(`cp '` + other + `' "$to"`), "flac changed the audio"},
		"flac with another rate": {flacs, "flac",
			encoder(`cp '` + faster + `' "$to"`), "flac changed"},
		"flac with other tags": {flacs, "flac",
			encoder(`whole "$@"; metaflac --set-tag=MOOD=Sad "$to"`),
			"flac changed"},
	} {
		t.Run(name, func(t *testing.T) {
			shortOnly(t, name, "lame missing", "flac killed",
				"flac with other audio")
			l := c.prepare(t)
			replace(t, c.program, c.commands)
			l.refusesImport(choice{}, c.want)
		})
	}

	// Only an import decodes MP3s.
	l := mp3s(t)
	l.imports(choice{})
	replace(t, "lame", "exit 3")
	l.override(strings.Replace(l.read(item+"/.jeeves/overrides.toml"),
		"[item]\n", jazz, 1))
	l.fix()
}
