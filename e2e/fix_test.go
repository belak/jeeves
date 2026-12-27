//go:build testhooks

package e2e

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/pelletier/go-toml/v2"
	"golang.org/x/sys/unix"

	"github.com/belak/jeeves/internal/core"
	musickind "github.com/belak/jeeves/internal/kinds/music"
)

const (
	first  = album + "/01. So What.flac"
	second = album + "/02. Blue in Green.flac"
	kob    = "incoming/kob"
)

// messy is an album that needs its tags written, its files renamed, and its
// folder moved.
func messy(t *testing.T) library {
	t.Helper()
	one := append(albumTags("1/2", "so what"), tag{"ENCODER", "Some Ripper"})
	l := kindOfBlue(t, kob, [2]track{
		{"a.flac", one},
		{"b.flac", albumTags("2", "blue in green")},
	})
	l.write(kob+"/rip.log", "log")
	l.write(kob+"/.jeeves/overrides.toml", "# mine\n[item]\ngenre = \"Jazz\"\n")
	return l
}

// tags returns a file's Vorbis comments, sorted.
func (l library) tags(path string) []string {
	l.t.Helper()
	out := run(l.t, "metaflac", "--export-tags-to=-", l.path(path))
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	slices.Sort(lines)
	return lines
}

func (l library) exists(path string) bool {
	_, err := os.Lstat(l.path(path))
	return err == nil
}

// yes runs fix --yes, which has to work.
func (l library) yes(args ...string) string {
	l.t.Helper()
	out := l.jeeves(append([]string{"fix", "--yes"}, args...)...)
	assert.Equal(l.t, 0, out.code, "%s%s", out.stdout, out.stderr)
	return out.stdout
}

// yesFails runs fix --yes, which has to fail.
func (l library) yesFails(args ...string) string {
	l.t.Helper()
	out := l.jeeves(append([]string{"fix", "--yes"}, args...)...)
	assert.Equal(l.t, 1, out.code, "%s%s", out.stdout, out.stderr)
	return out.stderr
}

// fix fixes a path, and checks that doing it again changes nothing.
func (l library) fix(path string) string {
	l.t.Helper()
	out := l.yes(path)
	l.assertSettled()
	return out
}

func (l library) assertSettled() {
	l.t.Helper()
	before := snapshot(l.t, l.root)
	assert.Equal(l.t, "no changes\n", l.yes())
	assert.Equal(l.t, before, snapshot(l.t, l.root))
}

// env runs a command with more in its environment.
func (l library) env(env string, args ...string) *exec.Cmd {
	cmd := jeevesCommand(args...)
	cmd.Dir = l.root
	cmd.Env = append(os.Environ(), env)
	return cmd
}

func assertFixed(t *testing.T, l library) {
	t.Helper()
	l.assertSettled()
	assert.Equal(t, []string{
		"ALBUM=Kind of Blue",
		"ALBUMARTIST=Miles Davis",
		"ARTIST=Miles Davis",
		"DATE=1959-08-17",
		"DISCNUMBER=1",
		"DISCTOTAL=1",
		"GENRE=Jazz",
		"REPLAYGAIN_ALBUM_GAIN=2.74 dB",
		"REPLAYGAIN_ALBUM_PEAK=0.302124",
		"REPLAYGAIN_TRACK_GAIN=2.74 dB",
		"REPLAYGAIN_TRACK_PEAK=0.302124",
		"TITLE=So What",
		"TRACKNUMBER=1",
		"TRACKTOTAL=2",
	}, l.tags(first))
	assert.SliceContains(t, l.tags(second), "TITLE=Blue in Green")
	assert.Equal(t, "log", l.read(album+"/rip.log"))
	overrides := l.read(overridesPath)
	assert.HasPrefix(t, overrides, "# mine\n")
	assert.False(t, l.exists("incoming"), "empty folders are removed")

	// Nothing is left over, and the audio still decodes to the same thing.
	entries, err := os.ReadDir(l.path(album + "/.jeeves"))
	assert.NoError(t, err)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	assert.Equal(t, []string{"lock.toml", "overrides.toml"}, names)
	run(t, "flac", "--test", "--silent", l.path(first), l.path(second))
}

// wholeAudio checks that both files are whole, wherever they are.
func wholeAudio(t *testing.T, l library, context string) {
	t.Helper()
	count := 0
	for path, content := range snapshot(t, l.root) {
		if strings.Contains(path, "/staging/") ||
			!strings.HasPrefix(content, "fLaC") {
			continue
		}
		run(t, "flac", "--test", "--silent", path)
		count++
	}
	assert.Equal(t, 2, count, "%s", context)
}

func TestFixesTagsNamesAndFolder(t *testing.T) {
	t.Parallel()
	l := messy(t)
	assert.HasSuffix(t, l.yes(), "fixed 1 item\n")
	assertFixed(t, l)
}

func TestAKillAtAnyPointIsRecoveredFrom(t *testing.T) {
	t.Parallel()
	for at := 1; ; at += stride(1) {
		l := messy(t)
		crash := func(at int) (bool, string) {
			cmd := l.env("JEEVES_CRASH_AT="+strconv.Itoa(at), "fix", "--yes")
			out, err := cmd.CombinedOutput()
			if err == nil {
				return false, string(out)
			}
			status := cmd.ProcessState.Sys().(syscall.WaitStatus)
			assert.Equal(t, syscall.SIGKILL, status.Signal(), "%d: %s", at, out)
			return true, string(out)
		}
		if killed, _ := crash(at); !killed {
			assert.True(t, at > 12, "only %d crash points", at)
			break
		}
		wholeAudio(t, l, strconv.Itoa(at))
		// Dying again while recovering is no different.
		crash(1)
		wholeAudio(t, l, strconv.Itoa(at))
		l.yes()
		assertFixed(t, l)
	}
}

// Every flush failing leaves whole files, and the next fix finishes.
func TestAFlushThatFailsIsRecoveredFrom(t *testing.T) {
	t.Parallel()
	for at := 1; ; at += stride(1) {
		l := messy(t)
		env := "JEEVES_FAIL_AT=" + strconv.Itoa(at) + ":" +
			strconv.Itoa(int(syscall.ENOSPC))
		cmd := l.env(env, "fix", "--yes")
		out, err := cmd.CombinedOutput()
		if err == nil {
			assert.True(t, at > 6, "only %d flushes", at)
			break
		}
		assert.Equal(t, 1, cmd.ProcessState.ExitCode(), "%d: %s", at, out)
		assert.Contains(t, string(out), "no space left on device", "%d", at)
		wholeAudio(t, l, strconv.Itoa(at))
		l.yes()
		assertFixed(t, l)
	}
}

func TestInterruptedRenamesAreReportedUntilFixed(t *testing.T) {
	t.Parallel()
	l := messy(t)
	// Late enough that every file is out of the way.
	for at := 1; !l.exists(kob + "/.jeeves/renaming/1"); at++ {
		_ = l.env("JEEVES_CRASH_AT="+strconv.Itoa(at), "fix", "--yes").Run()
		assert.True(t, at < 30)
	}
	for _, args := range [][]string{{"status"}, {"fix", "--dry-run"}} {
		before := snapshot(t, l.root)
		out := l.jeeves(args...)
		assert.Equal(t, 1, out.code)
		assert.Contains(t, out.stderr, "an earlier run was interrupted")
		assert.Contains(t, out.stderr, "help: run `jeeves fix`")
		assert.Equal(t, before, snapshot(t, l.root))
	}
	out := l.yes()
	assert.HasPrefix(t, out, "finished interrupted renames: "+album+"\n")
	assertFixed(t, l)
}

func TestFilesCanSwapNames(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write(overridesPath, "[file.\"1-01\"]\nnumber = 2\ntitle = \"Blue in Green\"\n"+
		"[file.\"1-02\"]\nnumber = 1\ntitle = \"So What\"\n")
	names := func() []string {
		entries, err := os.ReadDir(l.path(album))
		assert.NoError(t, err)
		var out []string
		for _, entry := range entries {
			out = append(out, entry.Name())
		}
		return out
	}
	before := names()
	l.fix(".")
	assert.Equal(t, before, names())
	assert.SliceContains(t, l.tags(first), "TITLE=So What")
}

// movedToDisc2 is a release with one disc, whose tracks have the same title
// and number once the second is moved to a disc 2.
func movedToDisc2(t *testing.T, item string) library {
	t.Helper()
	l := settled(t)
	l.edit(lockPath, "[item]\n", "[item]\ndiscs = 1\n", 1)
	l.edit(lockPath, "Blue in Green\"\n", "So What\"\n", -1)
	l.write(overridesPath,
		"[item]\n"+item+"[file.\"1-02\"]\ndisc = 2\nnumber = 1\n")
	return l
}

func assertTags(t *testing.T, l library, path string, want ...string) {
	t.Helper()
	got := l.tags(path)
	for _, tag := range want {
		assert.SliceContains(t, got, tag)
	}
}

func TestATrackCanMoveToADiscTheReleaseLacks(t *testing.T) {
	t.Parallel()
	l := movedToDisc2(t, "")
	l.fix(".")
	for _, disc := range []string{"1", "2"} {
		assertTags(t, l, album+"/"+disc+".01. So What.flac",
			"DISCNUMBER="+disc, "DISCTOTAL=2", "TITLE=So What",
			"TRACKNUMBER=1", "TRACKTOTAL=1")
	}
}

func TestAnOverriddenDiscCountIsUsedAsItIs(t *testing.T) {
	t.Parallel()
	l := movedToDisc2(t, "discs = 5\n")
	l.fix(".")
	assertTags(t, l, album+"/2.01. So What.flac", "DISCTOTAL=5")

	// One that is too low counts too, so the names leave out the disc.
	l = movedToDisc2(t, "discs = 1\n")
	assert.Contains(t, l.yesFails(), "would both be named 01. So What.flac")
	l.write(overridesPath, l.read(overridesPath)+"title = \"Other\"\n")
	l.fix(".")
	assertTags(t, l, album+"/01. Other.flac", "DISCNUMBER=2", "DISCTOTAL=1")
}

// spelled says whether the folders and file exist with exactly these names.
func (l library) spelled(path string) bool {
	_, ok := snapshot(l.t, l.root)[l.path(path)]
	return ok
}

func TestLetterCaseCanChange(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write(overridesPath, "[item]\nalbum = \"KIND OF BLUE\"\n"+
		"albumartist = \"MILES DAVIS\"\n[file.\"1-01\"]\ntitle = \"SO WHAT\"\n")
	l.fix(".")
	assert.True(t, l.spelled("MILES DAVIS/KIND OF BLUE (1959)/01. SO WHAT.flac"),
		"%v", snapshot(t, l.root))
}

// Items that disagree about a shared folder's spelling must not rename it back
// and forth.
func TestASharedParentSettles(t *testing.T) {
	t.Parallel()
	l := settled(t)
	run(t, "cp", "-R", l.path(album), l.path("Miles Davis/Copy (1959)"))
	l.write("Miles Davis/Copy (1959)/.jeeves/overrides.toml",
		"[item]\nalbum = \"Copy\"\nalbumartist = \"MILES DAVIS\"\n")
	l.yes()
	l.assertSettled()
}

func TestAsksBeforeChangingAnything(t *testing.T) {
	t.Parallel()
	l := messy(t)
	before := snapshot(t, l.root)
	out := l.jeeves("fix")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stdout, "  genre:\n    + Jazz\n")
	assert.Contains(t, out.stderr, "can't ask for approval without a terminal")
	assert.Equal(t, before, snapshot(t, l.root))

	// Python gives the command a terminal.
	answer := func(input string) string {
		cmd := exec.Command("python3", "-I", "-c",
			"import pty, sys; sys.exit(pty.spawn(sys.argv[1:]) >> 8)",
			jeeves, cliMode, "fix")
		cmd.Dir = l.root
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.Output()
		assert.NoError(t, err, "%s", out)
		return string(out)
	}
	said := answer("what\nN\n")
	assert.Contains(t, said, "Make these changes? [y/N] ")
	assert.Contains(t, said, "answer yes or no")
	assert.Contains(t, said, "nothing was changed")
	assert.Equal(t, before, snapshot(t, l.root))
	assert.Contains(t, answer("\n"), "nothing was changed")
	assert.Contains(t, answer("YES\n"), "fixed 1 item")
	assertFixed(t, l)
}

func TestARenamedFileChangesNothingUntilRestored(t *testing.T) {
	t.Parallel()
	l := messy(t)
	assert.NoError(t, os.Rename(l.path(kob+"/b.flac"), l.path(kob+"/c.flac")))
	before := snapshot(t, l.root)
	assert.Contains(t, l.yesFails(), "missing: b.flac (1-02)")
	assert.Equal(t, before, snapshot(t, l.root))

	assert.NoError(t, os.Rename(l.path(kob+"/c.flac"), l.path(kob+"/b.flac")))
	l.yes()
	assertFixed(t, l)
}

func TestNamesThatAreTakenStopTheFix(t *testing.T) {
	t.Parallel()
	l := messy(t)
	l.write(kob+"/01. so what.FLAC", "someone else's")
	assert.Contains(t, l.yesFails(), "needs a name that is taken")

	assert.NoError(t, os.Remove(l.path(kob+"/01. so what.FLAC")))
	l.write(album+"/notes.txt", "someone else's")
	before := snapshot(t, l.root)
	assert.Contains(t, l.yesFails(), "already exists")
	assert.Equal(t, before, snapshot(t, l.root))
}

func TestOneBadItemDoesNotStopTheFix(t *testing.T) {
	t.Parallel()
	l := messy(t)
	l.write("Bad/Item/.jeeves/lock.toml", "version = 9")
	assert.Contains(t, l.yesFails(), "unsupported version: 9")
	assert.NoError(t, os.RemoveAll(l.path("Bad")))
	assertFixed(t, l)
}

// Everything but the item folder can be lost or moved.
func TestAnItemCanBeCopied(t *testing.T) {
	t.Parallel()
	l := messy(t)
	l.fix(".")
	other := newLibrary(t, music)
	assert.NoError(t, os.MkdirAll(other.path("elsewhere"), 0o755))
	run(t, "cp", "-R", l.path(album), other.path("elsewhere/album"))
	other.fix(".")
	assertTags(t, other, first, "GENRE=Jazz")
}

func TestStatusSummarizesEachItem(t *testing.T) {
	t.Parallel()
	l := messy(t)
	l.write(kob+"/stray.flac", "")
	before := snapshot(t, l.root)
	out := l.jeeves("status")
	assert.Equal(t, output{
		0, "incoming/kob: 7 changes\n1 item, 1 out of date\n",
		"warning: not in the lockfile: incoming/kob/stray.flac\n",
	}, out)
	assert.Equal(t, before, snapshot(t, l.root))

	l.write("Bad/.jeeves/lock.toml", "version = 9")
	out = l.jeeves("status")
	assert.Equal(t, 1, out.code)
	assert.HasSuffix(t, out.stdout, "2 items, 1 out of date, 1 error\n")

	l.write(kob+"/Scans/.jeeves/lock.toml", "")
	out = l.jeeves("status")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "an item inside another one")
}

func TestFoldersWithoutALockfile(t *testing.T) {
	t.Parallel()
	l := settled(t)
	assert.NoError(t, os.MkdirAll(l.path("lost/.jeeves"), 0o755))
	l.write("other/.jeeves/library.toml", "")
	want := "warning: left out, since its .jeeves folder has no lock.toml: lost\n"
	for _, command := range [][]string{{"status"}, {"fix", "--yes"}} {
		for dir, want := range map[string]string{".": want, "lost": want, "Miles Davis": ""} {
			out := l.jeeves(append(command, dir)...)
			assert.Equal(t, 0, out.code, "%s", out.stderr)
			assert.Equal(t, want, out.stderr)
		}
	}
}

func TestInitMakesALibrary(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	assert.NoError(t, err)
	l := library{t: t, root: dir}
	assert.Equal(t, 1, l.jeeves("init", "films").code)
	assert.Equal(t, 1, l.jeeves("status").code)
	assert.Equal(t, output{0, "created " + dir + "/.jeeves/library.toml\n", ""},
		l.jeeves("init", "music"))
	assert.Equal(t, output{0, "0 items\n", ""}, l.jeeves("status"))
	assert.Equal(t, "no changes\n", l.yes())

	assert.NoError(t, os.Mkdir(l.path("inner"), 0o755))
	assert.Equal(t, 1, l.jeeves("-C", "inner", "init", "music").code)
	out := l.jeeves("init", "music")
	assert.Contains(t, out.stderr, "already in the library")

	books := library{t: t, root: t.TempDir()}
	assert.Equal(t, 0, books.jeeves("init", "books").code)
	assert.Equal(t, output{0, "0 items\n", ""}, books.jeeves("status"))
}

func TestBooksCantBeFixedYet(t *testing.T) {
	t.Parallel()
	l := newLibrary(t, "version = 1\nkind = \"books\"\n[names]\n"+
		"path = [\"{{ title }}\"]\nfile = \"{{ title }}\"\n")
	out := l.jeeves("fix", "--yes")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "can't be written yet, only --dry-run")
	assert.Equal(t, 0, l.jeeves("fix", "--dry-run").code)
}

// audio returns a FLAC's blocks other than comments and padding, and every
// byte after the metadata.
func audio(t *testing.T, path string) (blocks []string, frames string) {
	t.Helper()
	data, err := os.ReadFile(path)
	assert.NoError(t, err)
	data = data[bytes.Index(data, []byte("fLaC"))+4:]
	for {
		size := int(binary.BigEndian.Uint32(data) & 0xffffff)
		if kind := data[0] & 0x7f; kind != 1 && kind != 4 {
			blocks = append(blocks, string(kind)+string(data[4:4+size]))
		}
		last := data[0]&0x80 != 0
		data = data[4+size:]
		if last {
			return blocks, string(data)
		}
	}
}

// comments returns the file's comments as they are stored.
func comments(t *testing.T, l library, path string) []string {
	t.Helper()
	out := run(t, "metaflac", "--export-tags-to=-", l.path(path))
	return strings.Split(strings.TrimSuffix(out, "\n"), "\n")
}

func TestPicturesTheChannelMaskAndOtherBlocksSurvive(t *testing.T) {
	t.Parallel()
	l := settled(t)
	// A tiny PNG's header is all that metaflac needs.
	png := "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde"
	l.write("../p.png", png)
	// A front cover in the comments, as some programs store them.
	embedded := "AAAAAwAAAAlpbWFnZS9wbmcAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAANhYmM="
	kept := []string{
		"waveformatextensible_channel_mask=0x4",
		"METADATA_BLOCK_PICTURE=" + embedded,
		"coverart=YWJj",
	}
	for _, comment := range kept {
		run(t, "metaflac", "--set-tag="+comment, l.path(first))
	}
	run(t, "metaflac",
		"--import-picture-from=4||A back||"+l.path("../p.png"),
		"--import-picture-from=3||Front||"+l.path("../p.png"),
		l.path(first))
	run(t, "metaflac", "--set-tag=CUSTOM=x", l.path(first))
	// An application block, right after the 42 bytes that describe the audio.
	content := l.read(first)
	content = content[:42] + "\x02\x00\x00\x08testdata" + content[42:]
	// An ID3v1 tag at the end, and an ID3v2 tag in front.
	id3v1 := "TAG" + strings.Repeat("\x00", 124) + "\x08"
	id3v2 := "ID3\x04\x00\x00\x00\x00\x00\x0aTIT2\x00\x00\x00\x00\x00\x00"
	l.write(first, id3v2+content+id3v1)
	l.write(overridesPath, "[item]\ngenre = \"Jazz\"\n")

	blocks, frames := audio(t, l.path(first))
	assert.True(t, len(blocks) >= 4)
	assert.HasSuffix(t, frames, id3v1)
	assert.Contains(t, l.ok(album), "1-01 ID3v1 tag:\n    - (data)\n")
	l.fix(".")

	after, framesAfter := audio(t, l.path(first))
	assert.Equal(t, blocks, after)
	assert.True(t, frames == framesAfter+id3v1, "the audio changed")
	run(t, "flac", "--test", "--silent", l.path(first))
	got := comments(t, l, first)
	for _, comment := range kept {
		assert.SliceContains(t, got, comment)
	}
	assert.SliceContains(t, got, "GENRE=Jazz")
	assert.False(t, slices.Contains(got, "CUSTOM=x"))
	assert.True(t, strings.HasPrefix(l.read(first), "fLaC"))
}

func TestAPictureThatCantBeKeptStopsTheFix(t *testing.T) {
	t.Parallel()
	l := settled(t)
	// A picture block that is too short to be one.
	content := l.read(first)
	l.write(first, content[:42]+"\x06\x00\x00\x02no"+content[42:])
	l.write(overridesPath, "[item]\ngenre = \"Jazz\"\n")
	before := l.read(first)
	assert.Contains(t, l.yesFails(), "can't be kept")
	assert.Equal(t, before, l.read(first))
}

func TestPermissionsAreKept(t *testing.T) {
	t.Parallel()
	l := messy(t)
	for path, mode := range map[string]fs.FileMode{
		kob + "/a.flac": 0o444, kob + "/b.flac": 0o640,
		kob + "/.jeeves/lock.toml": 0o600,
	} {
		assert.NoError(t, os.Chmod(l.path(path), mode))
	}
	l.yes()
	for path, mode := range map[string]fs.FileMode{
		first: 0o444, second: 0o640, lockPath: 0o600,
	} {
		info, err := os.Stat(l.path(path))
		assert.NoError(t, err)
		assert.Equal(t, mode, info.Mode().Perm(), "%s", path)
	}
}

func TestEveryValueOfALockfileSurvivesARename(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.edit(lockPath, "[item]\n", "[item]\ngenre = \"\"\ncompilation = false\n"+
		"mb_albumartistid = [\"a\", \"b \\\"c\\\" \\\\ \\u007f\"]\n"+
		"original_date = \"1959\"\ndiscs = 1\n", 1)
	l.edit(lockPath, "number = 1\n", "number = 1\nlyrics = \"one\\ntwo\\t\"\n"+
		"mb_artistid = []\n", 1)
	l.write(overridesPath, "[file.\"1-01\".names]\ntitle = \"Other\"\n")
	l.yes() // Writes the tags that the added values ask for.
	before := decode(t, l.read(lockPath))
	l.write(overridesPath, "[file.\"1-01\".names]\ntitle = \"Third\"\n")
	l.fix(".")
	before["file"].(map[string]any)["1-01"].(map[string]any)["name"] =
		"01. Third.flac"
	assert.Equal(t, before, decode(t, l.read(lockPath)))
	text := l.read(lockPath)
	assert.Contains(t, text, "fetched = 2026-12-24\n")
	assert.True(t, strings.Index(text, `[file.'1-01']`) <
		strings.Index(text, `[file.'1-02']`))
}

func TestAHostilePendingFileIsRefused(t *testing.T) {
	t.Parallel()
	for _, pending := range []string{
		"step = \"collect\"\n[file.\"1-01\"]\nfrom = \"../x\"\nto = \"y\"\n",
		"step = \"collect\"\n[file.\"1-01\"]\nfrom = \"01. So What.flac\"\nto = \"../x\"\n",
		"step = \"collect\"\n[file.\"1-01\"]\nfrom = \"01. So What.flac\"\nto = \"/tmp/x\"\n",
		"step = \"collect\"\n[file.\"1-01\"]\nfrom = \"01. So What.flac\"\nto = \".JEEVES\"\n",
		"step = \"collect\"\n[file.\"9-99\"]\nfrom = \"rip.log\"\nto = \"y\"\n",
		"step = \"collect\"\n[file.\"1-01\"]\nfrom = \"rip.log\"\nto = \"y\"\n",
		"step = \"collect\"\n[file.\"1-01\"]\nfrom = \"01. So What.flac\"\nto = \"z\"\n" +
			"[file.\"1-02\"]\nfrom = \"02. Blue in Green.flac\"\nto = \"Z\"\n",
		"step = \"place\"\n[file.\"1-01\"]\nfrom = \"01. So What.flac\"\nto = \"gone\"\n",
		"step = \"place\"\n[folder]\nfrom = \"" + album + "\"\nto = \"../out\"\n",
		"step = \"place\"\n[folder]\nfrom = \"" + album + "\"\nto = \"/tmp/out\"\n",
		"step = \"place\"\n[folder]\nfrom = \"" + album + "\"\nto = \"a/.jeeves/b\"\n",
		"step = \"place\"\n[folder]\nfrom = \"../x\"\nto = \"y\"\n",
		"step = \"sideways\"\n",
		"step = \"place\"\n[folder]\nfrom = \"" + album + "\"\nto = \"a/.hidden\"\n",
		"step = \"place\"\n[folder]\nfrom = \"x\"\nto = \"" + album + "/below\"\n",
		"nonsense",
	} {
		l := settled(t)
		l.write(album+"/rip.log", "log")
		l.write(album+"/.jeeves/pending.toml", pending)
		before := snapshot(t, filepath.Dir(l.root))
		assert.Contains(t, l.yesFails(), "pending.toml", "%q", pending)
		assert.Equal(t, before, snapshot(t, filepath.Dir(l.root)), "%q", pending)
	}
}

func TestTwoRunsAtOnce(t *testing.T) {
	t.Parallel()
	// One that holds the item stops the other right away.
	l := messy(t)
	held, err := os.Open(l.path(kob + "/.jeeves"))
	assert.NoError(t, err)
	defer held.Close()
	assert.NoError(t, unix.Flock(int(held.Fd()), unix.LOCK_EX))
	before := snapshot(t, l.root)
	assert.Contains(t, l.yesFails(), "another run of jeeves is working on it")
	assert.Equal(t, before, snapshot(t, l.root))
	assert.NoError(t, unix.Flock(int(held.Fd()), unix.LOCK_UN))

	// Two that race never damage anything.
	runs := []*exec.Cmd{l.env("", "fix", "--yes"), l.env("", "fix", "--yes")}
	for _, cmd := range runs {
		assert.NoError(t, cmd.Start())
	}
	for _, cmd := range runs {
		_ = cmd.Wait()
	}
	l.yes()
	assertFixed(t, l)
}

func skipRoot(t *testing.T) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root can write anything")
	}
}

func chmod(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	assert.NoError(t, os.Chmod(path, mode))
	t.Cleanup(func() { _ = os.Chmod(path, 0o755) })
}

func TestAReadOnlyFolderLosesNothing(t *testing.T) {
	t.Parallel()
	skipRoot(t)
	l := messy(t)
	chmod(t, l.path(kob), 0o555)
	assert.Contains(t, l.yesFails(), "permission denied")
	wholeAudio(t, l, "read-only item")
	assert.NoError(t, os.Chmod(l.path(kob), 0o755))
	l.yes()
	assertFixed(t, l)

	// The folder above stops the move, which is the last step.
	l = messy(t)
	chmod(t, l.path("incoming"), 0o555)
	assert.Contains(t, l.yesFails(), "permission denied")
	wholeAudio(t, l, "read-only parent")
	assert.NoError(t, os.Chmod(l.path("incoming"), 0o755))
	l.yes()
	assertFixed(t, l)
}

func TestJunkGoesWithEmptiedParents(t *testing.T) {
	t.Parallel()
	l := settled(t)
	assert.NoError(t, os.MkdirAll(l.path("old/deep"), 0o755))
	assert.NoError(t, os.Rename(l.path(album), l.path("old/deep/kob")))
	l.write("old/.DS_Store", "x")
	l.write("old/deep/._kob", "x")
	l.write("old/deep/Thumbs.db", "x")
	l.fix(".")
	assert.False(t, l.exists("old"))
	assert.True(t, l.exists(first))

	// Anything else stays, with the junk.
	assert.NoError(t, os.MkdirAll(l.path("old"), 0o755))
	assert.NoError(t, os.Rename(l.path(album), l.path("old/kob")))
	l.write("old/.DS_Store", "x")
	l.write("old/notes", "x")
	l.fix(".")
	assert.True(t, l.exists("old/.DS_Store"))
}

func TestNothingMovesThroughALink(t *testing.T) {
	t.Parallel()
	l := messy(t)
	assert.NoError(t, os.MkdirAll(l.path("../outside"), 0o755))
	assert.NoError(t, os.Symlink("../outside", l.path("Miles Davis")))
	before := snapshot(t, l.root)
	assert.Contains(t, l.yesFails(), "is behind a link")
	assert.Equal(t, before, snapshot(t, l.root))
}

func decode(t *testing.T, text string) map[string]any {
	t.Helper()
	out := map[string]any{}
	assert.NoError(t, toml.Unmarshal([]byte(text), &out))
	return out
}

func TestAKillWhileChangingLetterCaseIsRecoveredFrom(t *testing.T) {
	t.Parallel()
	const changed = "MILES DAVIS/KIND OF BLUE (1959)/"
	for at := 1; ; at += stride(1) {
		l := settled(t)
		// The tracks swap names too.
		l.write(overridesPath, "[item]\nalbum = \"KIND OF BLUE\"\n"+
			"albumartist = \"MILES DAVIS\"\n"+
			"[file.\"1-01\"]\nnumber = 2\ntitle = \"Blue in Green\"\n"+
			"[file.\"1-02\"]\nnumber = 1\ntitle = \"So What\"\n")
		cmd := l.env("JEEVES_CRASH_AT="+strconv.Itoa(at), "fix", "--yes")
		if out, err := cmd.CombinedOutput(); err == nil {
			assert.True(t, at > 12, "only %d crash points: %s", at, out)
			break
		}
		wholeAudio(t, l, strconv.Itoa(at))
		l.yes()
		l.assertSettled()
		for _, name := range []string{
			"01. So What.flac", "02. Blue in Green.flac",
		} {
			assert.True(t, l.spelled(changed+name), "%d: %s", at, name)
		}
		assertTags(t, l, changed+"01. So What.flac", "TITLE=So What")
	}
}

// A file that changes between the review and the approval stops the fix.
func TestAChangeAfterTheReviewStopsTheFix(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(library){
		"a tag": func(l library) {
			run(t, "metaflac", "--set-tag=NEW=x", l.path(kob+"/a.flac"))
		},
		"the overrides": func(l library) {
			l.write(kob+"/.jeeves/overrides.toml",
				"# new\n[item]\ngenre = \"Jazz\"\n")
		},
		"the lockfile": func(l library) {
			l.write(kob+"/.jeeves/lock.toml",
				l.read(kob+"/.jeeves/lock.toml")+"# new\n")
		},
	} {
		l := messy(t)
		kinds := map[string]core.Kind{"music": musickind.Kind{}}
		opened, err := core.Open(l.root, kinds)
		assert.NoError(t, err)
		plan, err := opened.Plan(kob)
		assert.NoError(t, err)
		change(l)
		before := snapshot(t, l.root)
		_, err = opened.Apply(plan)
		var changed *core.ChangedError
		assert.True(t, errors.As(err, &changed), "%s: %v", name, err)
		assert.Equal(t, before, snapshot(t, l.root), "%s", name)
	}
}

func TestFilesLeftInRenamingStopTheFix(t *testing.T) {
	t.Parallel()
	l := messy(t)
	l.write(kob+"/.jeeves/renaming/0", "someone's")
	before := snapshot(t, l.root)
	assert.Contains(t, l.yesFails(), "renaming: folder isn't empty")
	assert.Equal(t, before, snapshot(t, l.root))
}

// Folders that are there can have names that Jeeves never gives one.
func TestAKillInAFolderWithAnOddNameIsRecoveredFrom(t *testing.T) {
	t.Parallel()
	for _, folder := range []string{`in/AC\DC`, ".incoming/kob"} {
		for at := 1; ; at += stride(1) {
			l := kindOfBlue(t, folder, [2]track{
				{"a.flac", albumTags("1", "So What")},
				{"b.flac", albumTags("2", "Blue in Green")},
			})
			cmd := l.env("JEEVES_CRASH_AT="+strconv.Itoa(at),
				"fix", "--yes", folder)
			if out, err := cmd.CombinedOutput(); err == nil {
				assert.True(t, at > 8, "only %d crash points: %s", at, out)
				break
			}
			// Hidden folders are only looked in when named.
			path := "."
			if l.exists(folder) {
				path = folder
			}
			l.yes(path)
			l.assertSettled()
			assert.True(t, l.spelled(first), "%s %d", folder, at)
			assert.True(t, l.spelled(second), "%s %d", folder, at)
		}
	}
}

func TestLinksInRenamingAreRefused(t *testing.T) {
	t.Parallel()
	const pending = "step = \"%s\"\n[file.\"1-01\"]\n" +
		"from = \"01. So What.flac\"\nto = \"new.flac\"\n"
	renaming := album + "/.jeeves/renaming"
	for _, step := range []string{"collect", "place"} {
		for name, setUp := range map[string]func(library){
			"the folder": func(l library) {
				l.write("../outside/0", "theirs")
				assert.NoError(t, os.Symlink(
					l.path("../outside"), l.path(renaming)))
			},
			"a file": func(l library) {
				l.write("../outside/0", "theirs")
				assert.NoError(t, os.Mkdir(l.path(renaming), 0o755))
				assert.NoError(t, os.Symlink(
					l.path("../outside/0"), l.path(renaming+"/0")))
			},
			"a folder for a file": func(l library) {
				l.write(renaming+"/0/x", "theirs")
			},
		} {
			l := settled(t)
			l.write(album+"/.jeeves/pending.toml",
				fmt.Sprintf(pending, step))
			setUp(l)
			before := snapshot(t, filepath.Dir(l.root))
			assert.Contains(t, l.yesFails(), "renaming", "%s %s", step, name)
			assert.Equal(t, before, snapshot(t, filepath.Dir(l.root)),
				"%s %s", step, name)
		}
	}
}

func TestOnlyFoldersThatHeldTheItemAreRemoved(t *testing.T) {
	t.Parallel()
	l := settled(t)
	assert.NoError(t, os.MkdirAll(l.path("empty/deep"), 0o755))
	l.write(album+"/.jeeves/pending.toml", "step = \"place\"\n"+
		"[folder]\nfrom = \"empty/deep/kob\"\nto = \"elsewhere\"\n")
	l.yes()
	assert.True(t, l.exists("empty/deep"))
	assert.True(t, l.exists(first))
}

func TestAListWithAnEmptyStringCanBeFixed(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.edit(lockPath, "number = 1\n",
		"number = 1\nmb_artistid = [\"a\", \"\"]\n", 1)
	l.write(overridesPath, "[item]\nmb_albumartistid = [\"\"]\n")
	l.fix(".")
	assertTags(t, l, first, "MUSICBRAINZ_ARTISTID=a")
}

// A new library has all of its library.toml, or none.
func TestInitLeavesNoPartialLibrary(t *testing.T) {
	t.Parallel()
	whole, err := os.ReadFile("../internal/kinds/music/library.toml")
	assert.NoError(t, err)
	for _, env := range []string{
		"JEEVES_CRASH_AT=%d",
		"JEEVES_FAIL_AT=%d:" + strconv.Itoa(int(syscall.ENOSPC)),
	} {
		for at := 1; ; at += stride(1) {
			l := library{t: t, root: t.TempDir()}
			err := l.env(fmt.Sprintf(env, at), "init", "music").Run()
			config := l.path(".jeeves/library.toml")
			content, readErr := os.ReadFile(config)
			if readErr == nil {
				assert.Equal(t, string(whole), string(content), "%s %d", env, at)
			} else {
				assert.IsError(t, readErr, fs.ErrNotExist)
				out := l.jeeves("init", "music")
				assert.Equal(t, 0, out.code, "%s %d: %s", env, at, out.stderr)
			}
			if err == nil {
				assert.True(t, at > 1)
				break
			}
		}
	}
}
