package fetch

// Keeps responses on disk. Losing them, or damage to them, only costs a
// request.

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// keptFor is how long a response is used.
const keptFor = 24 * time.Hour

// Cache is where responses are kept between runs, and whether to use them.
type Cache struct {
	Folder string // empty if nothing is kept
	// Again asks again for what an earlier run was told. What the source says
	// now is still kept.
	Again bool
}

// path is the file for the response to a request, or empty.
func (c Cache) path(source, request string) string {
	if c.Folder == "" {
		return ""
	}
	name := fmt.Sprintf("%x.json", sha256.Sum256([]byte(request)))
	return filepath.Join(c.Folder, source, name)
}

// load returns a response that isn't too old. A file's time is when it came.
func load(path string) ([]byte, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, false
	}
	// One from the future is from when the clock was wrong.
	if age := time.Since(info.ModTime()); age < 0 || age > keptFor {
		return nil, false
	}
	body, err := os.ReadFile(path)
	return body, err == nil
}

// save keeps a response, in one step. Failing to is no reason to stop.
func save(path string, body []byte) {
	if path == "" || os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	staged, err := os.CreateTemp(filepath.Dir(path), "new-*")
	if err != nil {
		return
	}
	// Gone already after the rename.
	defer func() { _ = os.Remove(staged.Name()) }()
	_, err = staged.Write(body)
	if staged.Close() != nil || err != nil {
		return
	}
	now := time.Now()
	if os.Chtimes(staged.Name(), now, now) == nil {
		_ = os.Rename(staged.Name(), path)
	}
}

// drop forgets a response, which the source has since taken back.
func drop(path string) {
	if path != "" {
		_ = os.Remove(path)
	}
}

// prune removes the responses beside this one that are too old to be used.
func prune(path string) {
	if path == "" {
		return
	}
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return
	}
	for _, file := range files {
		info, err := file.Info()
		if err == nil && time.Since(info.ModTime()) > keptFor {
			_ = os.Remove(filepath.Join(filepath.Dir(path), file.Name()))
		}
	}
}
