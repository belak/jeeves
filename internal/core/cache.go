package core

// Remembers the hashes that are slow to calculate. Losing it, or damage to it,
// only costs time.

import (
	"crypto/md5"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/pelletier/go-toml/v2"
)

type cache struct {
	dir string // empty if nothing is kept
}

type cacheEntry struct {
	Stat []int64 `toml:"stat"`
	Hash string  `toml:"hash"`
}

// userCache is in $XDG_CACHE_HOME or ~/.cache.
func userCache() cache {
	base := os.Getenv("XDG_CACHE_HOME")
	if base == "" {
		home := os.Getenv("HOME")
		if home == "" {
			return cache{}
		}
		base = filepath.Join(home, ".cache")
	}
	return cacheIn(filepath.Join(base, "jeeves"))
}

// cacheIn keeps nothing if dir is in a library, whichever that is, since it
// would end up in what gets copied or synced.
func cacheIn(dir string) cache {
	if dir == "" {
		return cache{}
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return cache{}
	}
	// What doesn't exist yet would be made in the closest folder that does.
	above := dir
	for {
		resolved, err := filepath.EvalSymlinks(above)
		if err == nil {
			above = resolved
			break
		}
		if above == filepath.Dir(above) {
			return cache{}
		}
		above = filepath.Dir(above)
	}
	for {
		// One that can't be told counts too.
		if found, err := exists(libraryPath(above)); found || err != nil {
			return cache{}
		}
		if above == filepath.Dir(above) {
			return cache{dir}
		}
		above = filepath.Dir(above)
	}
}

// path is the file for an item, by the absolute path of its folder.
func (c cache) path(item string) string {
	name := fmt.Sprintf("%x.toml", md5.Sum([]byte(item)))
	return filepath.Join(c.dir, "hashes", name)
}

// entries are the cached hashes of an item's files, by name.
type entries map[string]cacheEntry

// load returns what is cached for an item, which is nothing if that can't be
// read.
func (c cache) load(item string) entries {
	if c.dir == "" {
		return entries{}
	}
	text, err := os.ReadFile(c.path(item))
	if err != nil {
		return entries{}
	}
	var out entries
	if toml.Unmarshal(text, &out) != nil || out == nil {
		return entries{}
	}
	return out
}

// get returns the hash of a file whose stat is still what it was when hashed.
func (e entries) get(name string, stat fileStat) (ContentHash, bool) {
	entry, ok := e[name]
	if !ok || !slices.Equal(entry.Stat, stat.numbers()) {
		return "", false
	}
	return parseContentHash(entry.Hash)
}

func (e entries) set(name string, stat fileStat, hash ContentHash) {
	e[name] = cacheEntry{stat.numbers(), string(hash)}
}

// save replaces what is cached for an item, in one step. Failing to is no
// reason to stop.
func (c cache) save(item string, files entries) {
	if c.dir == "" || len(files) == 0 {
		return
	}
	var out tomlWriter
	for _, name := range slices.Sorted(maps.Keys(files)) {
		out.table(name)
		var numbers []any
		for _, n := range files[name].Stat {
			numbers = append(numbers, n)
		}
		out.value("stat", numbers)
		out.value("hash", files[name].Hash)
	}
	path := c.path(item)
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	staged, err := os.CreateTemp(filepath.Dir(path), "new-*")
	if err != nil {
		return
	}
	// Gone already after the rename.
	defer func() { _ = os.Remove(staged.Name()) }()
	_, err = staged.Write(out.bytes())
	if staged.Close() == nil && err == nil {
		_ = os.Rename(staged.Name(), path)
	}
}

// drop forgets an item.
func (c cache) drop(item string) {
	if c.dir != "" {
		_ = os.Remove(c.path(item))
	}
}
