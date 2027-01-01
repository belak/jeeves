package core

// Remembers hashes and notes that are slow to calculate. Losing
// them, or damage to them, only costs time.

import (
	"crypto/md5"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
)

type cache struct {
	dir string // empty if nothing is kept
}

type cacheEntry struct {
	Stat []int64 `json:"stat"`
	Hash string  `json:"hash"`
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
	name := fmt.Sprintf("%x.json", md5.Sum([]byte(item)))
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
	if json.Unmarshal(text, &out) != nil || out == nil {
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
	writeCache(c.path(item), files)
}

// writeCache replaces a file of the cache in one step. Failing to is no reason
// to stop.
func writeCache(path string, content any) {
	out, err := json.Marshal(content)
	if err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	staged, err := os.CreateTemp(filepath.Dir(path), "new-*")
	if err != nil {
		return
	}
	// Gone already after the rename.
	defer func() { _ = os.Remove(staged.Name()) }()
	_, err = staged.Write(out)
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

// responses is the folder for what metadata sources answer, or empty.
func (c cache) responses() string {
	if c.dir == "" {
		return ""
	}
	return filepath.Join(c.dir, "responses")
}

func (c cache) notePath(key string) string {
	name := fmt.Sprintf("%x.json", md5.Sum([]byte(key)))
	return filepath.Join(c.dir, "notes", name)
}

// Recall returns what a kind noted.
func (c cache) Recall(key string) (string, bool) {
	if c.dir == "" {
		return "", false
	}
	text, err := os.ReadFile(c.notePath(key))
	if err != nil {
		return "", false
	}
	var out string
	return out, json.Unmarshal(text, &out) == nil
}

// Note keeps something that a kind worked out.
func (c cache) Note(key, value string) {
	if c.dir != "" {
		writeCache(c.notePath(key), value)
	}
}

// memoNotes keeps notes available during a command even when disk caching is
// disabled, including while checking staged files.
type memoNotes struct {
	memory *sync.Map
	disk   cache
}

func (m memoNotes) Recall(key string) (string, bool) {
	if value, ok := m.memory.Load(key); ok {
		return value.(string), true
	}
	return m.disk.Recall(key)
}

func (m memoNotes) Note(key, value string) {
	m.memory.Store(key, value)
	m.disk.Note(key, value)
}
