package core

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	"golang.org/x/sys/unix"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	assert.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	assert.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

func gone(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}

func TestOnlyJunkGoesWithAFolder(t *testing.T) {
	t.Parallel()
	junk := []string{".DS_Store", "._01. X.flac", "thumbs.db", "Desktop.ini"}
	for _, theirs := range []string{"", ".notes", "x.txt", "sub/x"} {
		folder := filepath.Join(t.TempDir(), "a")
		for _, name := range junk {
			write(t, filepath.Join(folder, name), "")
		}
		if theirs != "" {
			write(t, filepath.Join(folder, theirs), "")
		}
		err := removeEmpty(folder)
		assert.Equal(t, theirs == "", err == nil, "%q", theirs)
		assert.Equal(t, theirs == "", gone(folder), "%q", theirs)
		if theirs != "" {
			assert.False(t, gone(filepath.Join(folder, junk[0])), "%q", theirs)
		}
	}

	// Nothing is removed through a link.
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a/.DS_Store"), "")
	link := filepath.Join(dir, "link")
	assert.NoError(t, os.Symlink("a", link))
	assert.Error(t, removeEmpty(link))
	assert.False(t, gone(filepath.Join(dir, "a/.DS_Store")))
}

func TestEmptiedParentsNeverGoThroughALinkOrTakeTheRoot(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "root")
	outside := filepath.Join(filepath.Dir(root), "outside")
	assert.NoError(t, os.MkdirAll(filepath.Join(outside, "empty"), 0o755))
	assert.NoError(t, os.MkdirAll(filepath.Join(root, "a/b"), 0o755))
	assert.NoError(t, os.Symlink("../outside", filepath.Join(root, "link")))

	removeEmptyParents(root, "link/empty/item")
	assert.False(t, gone(filepath.Join(outside, "empty")))
	removeEmptyParents(root, "a/b/item")
	assert.True(t, gone(filepath.Join(root, "a")))
	assert.False(t, gone(root))
}

func TestClearingStagingDoesNotFollowLinks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	item, other := filepath.Join(dir, "item"), filepath.Join(dir, "other")
	write(t, filepath.Join(other, "x"), "x")
	write(t, filepath.Join(item, ".jeeves/staging/a/y"), "y")
	staging := stagingDir(item)
	assert.NoError(t, os.Symlink(other, filepath.Join(staging, "link")))
	assert.NoError(t, clearStaging(item))
	assert.True(t, gone(staging))
	assert.False(t, gone(filepath.Join(other, "x")))

	// Staging itself can be a link.
	assert.NoError(t, os.Symlink(other, staging))
	assert.NoError(t, createStaging(item))
	assert.False(t, gone(filepath.Join(other, "x")))
	info, err := os.Lstat(staging)
	assert.NoError(t, err)
	assert.True(t, info.IsDir())
}

// As when a disk was unplugged, and only the folder where it was mounted is
// left.
func TestFoldersAboveAnItemAreNotMadeAgain(t *testing.T) {
	t.Parallel()
	item := filepath.Join(t.TempDir(), "a")
	assert.Error(t, createStaging(item))
	assert.True(t, gone(item))
	root := filepath.Join(t.TempDir(), "unplugged")
	assert.Error(t, moveItem(root, "old", "new/item"))
	assert.True(t, gone(root))
}

func TestRenamingNeverReplaces(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	write(t, a, "a")
	write(t, b, "b")
	assert.IsError(t, renameNew(a, b), fs.ErrExist)
	content, err := os.ReadFile(b)
	assert.NoError(t, err)
	assert.Equal(t, "b", string(content))
}

// Some filesystems can't check and rename in one step.
func TestRenamingNeverReplacesWithoutHelp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	write(t, a, "a")
	write(t, b, "b")
	without := func(string, string) error { return unix.ENOTSUP }
	assert.IsError(t, renameNewWith(without, a, b), fs.ErrExist)
	assert.False(t, gone(a))
	assert.NoError(t, renameNewWith(without, a, filepath.Join(dir, "c")))
	assert.True(t, gone(a))
}

func TestOnlyRegularFilesAreRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file, link := filepath.Join(dir, "a"), filepath.Join(dir, "link")
	write(t, file, "a")
	assert.NoError(t, os.Symlink("a", link))
	_, err := statFile(link)
	assert.Error(t, err)

	// A change that keeps the size and time is noticed.
	before, err := statFile(file)
	assert.NoError(t, err)
	info, err := os.Stat(file)
	assert.NoError(t, err)
	time.Sleep(20 * time.Millisecond)
	write(t, file, "b")
	assert.NoError(t, os.Chtimes(file, time.Time{}, info.ModTime()))
	after, err := statFile(file)
	assert.NoError(t, err)
	assert.NotEqual(t, before, after)
}

func TestTheGuard(t *testing.T) {
	t.Parallel()
	item := t.TempDir()
	assert.NoError(t, os.Mkdir(filepath.Join(item, dir), 0o755))

	// One that changes the item keeps everyone else out right away.
	alone, err := takeItem(item)
	assert.NoError(t, err)
	start := time.Now()
	for _, take := range []func(string) (guard, error){takeItem, shareItem} {
		_, err = take(item)
		assert.Contains(t, err.Error(), "another run of jeeves is working on it")
	}
	assert.True(t, time.Since(start) < time.Second)
	// A program that is just being started has a copy of the open folder.
	inherited, err := unix.Dup(int(alone.folder.Fd()))
	assert.NoError(t, err)
	defer func() { _ = unix.Close(inherited) }()
	alone.Close()

	// One that reads it is waited for.
	reading, err := shareItem(item)
	assert.NoError(t, err)
	also, err := shareItem(item)
	assert.NoError(t, err)
	also.Close()
	go func() {
		time.Sleep(200 * time.Millisecond)
		reading.Close()
	}()
	start = time.Now()
	alone, err = takeItem(item)
	assert.NoError(t, err)
	assert.True(t, time.Since(start) >= 200*time.Millisecond)
	alone.Close()
	assert.True(t, unsupported(unix.ENOTSUP))
}

func TestAReaderThatStaysStopsAChange(t *testing.T) {
	t.Parallel()
	item := t.TempDir()
	assert.NoError(t, os.Mkdir(filepath.Join(item, dir), 0o755))
	reading, err := shareItem(item)
	assert.NoError(t, err)
	defer reading.Close()
	writer, err := openGuard(item)
	assert.NoError(t, err)
	defer writer.Close()
	err = writer.waitAlone(item, 0)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "still reading it")
}

func TestSharedParentsKeepTheirSpelling(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write(t, filepath.Join(root, "Artist/one/x"), "")
	write(t, filepath.Join(root, "Artist/.DS_Store"), "")
	if gone(filepath.Join(root, "ARTIST")) {
		t.Skip("the filesystem tells letter cases apart")
	}
	got, err := settle(root, "Artist/one", "ARTIST/one")
	assert.NoError(t, err)
	assert.Equal(t, "ARTIST/one", got)

	write(t, filepath.Join(root, "Artist/two/x"), "")
	got, err = settle(root, "Artist/one", "ARTIST/one")
	assert.NoError(t, err)
	assert.Equal(t, "Artist/one", got)
}

func TestAGrandparentThatOthersShareKeepsItsSpelling(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write(t, filepath.Join(root, "jazz/Artist/A/x"), "")
	if gone(filepath.Join(root, "JAZZ")) {
		t.Skip("the filesystem tells letter cases apart")
	}
	got, err := settle(root, "jazz/Artist/A", "Jazz/Artist/A")
	assert.NoError(t, err)
	assert.Equal(t, "Jazz/Artist/A", got)

	write(t, filepath.Join(root, "jazz/Artist/B/x"), "")
	for _, item := range []string{"A", "B"} {
		got, err = settle(root, "jazz/Artist/"+item, "Jazz/Artist/"+item)
		assert.NoError(t, err)
		assert.Equal(t, "jazz/Artist/"+item, got)
	}
}

func TestWrittenStringsReadBackAsThemselves(t *testing.T) {
	t.Parallel()
	odd := "a\"b\\c\nd\te\x00f\x7f\r é ❤"
	var out tomlWriter
	out.table("file", odd)
	out.value(odd, []any{odd, int64(-1), true})
	s, err := parseSection("x", out.Bytes())
	assert.NoError(t, err)
	files, err := s.files()
	assert.NoError(t, err)
	assert.Equal(t, FileKey(odd), files[0].key)
	assert.Equal(t, []any{odd, int64(-1), true}, files[0].table[odd].([]any))
}
