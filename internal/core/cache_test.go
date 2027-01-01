package core

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	"golang.org/x/sys/unix"
)

func TestFatHasNoInodes(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	var stats []unix.Stat_t
	for i, modified := range []time.Time{
		time.Unix(1001, 123), time.Unix(1000, 0),
	} {
		path := filepath.Join(folder, string(rune('a'+i)))
		write(t, path, "x")
		assert.NoError(t, os.Chtimes(path, modified, modified))
		var stat unix.Stat_t
		assert.NoError(t, unix.Lstat(path, &stat))
		stats = append(stats, stat)
	}
	assert.Equal(t,
		newFileStat(stats[0], true), newFileStat(stats[1], true))
	assert.NotEqual(t,
		newFileStat(stats[0], false), newFileStat(stats[1], false))
}

func TestCache(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	c := cacheIn(filepath.Join(base, "cache"))
	stat := fileStat{size: 1, inode: 2, modified: unix.Timespec{Sec: 3}}
	odd := "a\"b\n.mp3"
	files := entries{}
	files.set(odd, stat, "mpeg-md5:ab")

	_, ok := c.load("/item").get(odd, stat)
	assert.False(t, ok)
	c.save("/item", files)
	hash, ok := c.load("/item").get(odd, stat)
	assert.True(t, ok)
	assert.Equal(t, "mpeg-md5:ab", hash)
	changed := stat
	changed.changed.Nsec = 1
	for _, miss := range []struct {
		item, name string
		stat       fileStat
	}{
		{"/other", odd, stat},
		{"/item", "b.mp3", stat},
		{"/item", odd, changed},
	} {
		_, ok = c.load(miss.item).get(miss.name, miss.stat)
		assert.False(t, ok, "%v", miss)
	}

	for _, damaged := range []string{
		"nonsense", `{"x":{"stat":1}}`, "", "null",
		`{"a.mp3":{"stat":[1,3,0,0,0,2],"hash":"nope"}}`,
	} {
		write(t, c.path("/item"), damaged)
		_, ok = c.load("/item").get("a.mp3", stat)
		assert.False(t, ok, "%q", damaged)
	}
	c.drop("/item")
	assert.True(t, gone(c.path("/item")))

	assert.NoError(t, os.Chmod(filepath.Dir(c.path("/item")), 0o555))
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(c.path("/item")), 0o755) })
	c.save("/item", files)

	// Nothing is saved without a folder, or with one in a library.
	cacheIn("").save("/item", files)
	library := filepath.Join(base, "library")
	write(t, libraryPath(library), "")
	link := filepath.Join(base, "link")
	assert.NoError(t, os.Symlink(library, link))
	for _, folder := range []string{library, link} {
		inside := cacheIn(filepath.Join(folder, "new/cache"))
		inside.save("/item", files)
		assert.True(t, gone(filepath.Join(library, "new")))
		assert.Equal(t, "", inside.responses())
	}
}
