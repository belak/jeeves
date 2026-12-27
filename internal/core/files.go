package core

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// fileStat is what tells that a file changed without reading it.
type fileStat struct {
	size              int64
	modified, changed unix.Timespec
	inode             uint64
	coarse            bool // whether the time is in steps of 2 seconds
}

// newFileStat leaves out what FAT and exFAT make up, and keeps the time in the
// steps of 2 seconds that they have.
func newFileStat(stat unix.Stat_t, fat bool) fileStat {
	if fat {
		seconds := stat.Mtim.Sec
		return fileStat{size: stat.Size,
			modified: unix.Timespec{Sec: seconds - seconds&1}, coarse: true}
	}
	return fileStat{size: stat.Size, modified: stat.Mtim,
		changed: stat.Ctim, inode: stat.Ino}
}

func (s fileStat) numbers() []int64 {
	return []int64{s.size, int64(s.modified.Sec), int64(s.modified.Nsec),
		int64(s.changed.Sec), int64(s.changed.Nsec), int64(s.inode)}
}

// movedTo says whether after can be the same file under another name, which
// changes the time of its inode.
func (s fileStat) movedTo(after fileStat) bool {
	after.changed = s.changed
	return s == after
}

// statFile refuses anything but a regular file, so that a link is never
// replaced by a copy of what it points to.
func statFile(path string) (fileStat, error) {
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		return fileStat{}, invalid(path, err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return fileStat{}, invalid(path, errNotRegular)
	}
	return newFileStat(stat, onFAT(path)), nil
}

// unsupported says whether an error means that a filesystem can't do something
// at all.
func unsupported(err error) bool {
	for _, code := range []syscall.Errno{
		unix.EINVAL, unix.ENOTSUP, unix.EOPNOTSUPP, unix.ENOSYS, unix.ENOTTY,
	} {
		if errors.Is(err, code) {
			return true
		}
	}
	return false
}

// flush waits until a file or folder is on the disk, if the filesystem can do
// that.
func flush(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return invalid(path, err)
	}
	defer file.Close()
	err = failPoint()
	if err == nil {
		// On macOS, this also empties the disk's own cache.
		err = refusedByFAT(path, file.Sync())
	}
	if unsupported(err) {
		err = refusedByFAT(path, unix.Fsync(int(file.Fd())))
	}
	if err != nil && !unsupported(err) {
		return invalid(path, err)
	}
	return nil
}

// renameNew renames without ever replacing what is at the new path.
func renameNew(from, to string) error {
	return renameNewWith(renameExclusive, from, to)
}

// renameNewWith is renameNew with the system's exclusive rename passed in.
func renameNewWith(
	exclusive func(string, string) error, from, to string,
) error {
	err := refusedByFAT(to, nil)
	if err == nil {
		err = exclusive(from, to)
	}
	if unsupported(err) {
		// Not every filesystem can check and rename in one step.
		var taken bool
		if taken, err = exists(to); err == nil {
			if taken {
				err = fs.ErrExist
			} else {
				err = os.Rename(from, to)
			}
		}
	}
	if err != nil {
		return fmt.Errorf("renaming %s to %s: %w",
			escape(from), escape(to), err)
	}
	crashPoint()
	return nil
}

// stagingDir is an item's folder for files that aren't finished. It is in the
// item so that a rename out of it stays on one filesystem.
func stagingDir(item string) string {
	return filepath.Join(item, dir, "staging")
}

// createStaging empties the staging folder and makes sure it exists.
func createStaging(item string) error {
	if err := clearStaging(item); err != nil {
		return err
	}
	// Not MkdirAll, which would make an item again on an unplugged disk.
	if err := os.Mkdir(stagingDir(item), 0o755); err != nil {
		return invalid(stagingDir(item), err)
	}
	return nil
}

// clearStaging deletes the staging folder. Links in it are removed and not
// followed, and a folder on another disk is an error.
func clearStaging(item string) error {
	staging := stagingDir(item)
	var disk uint64
	err := filepath.WalkDir(staging,
		func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return err
			}
			var stat unix.Stat_t
			if err := unix.Lstat(path, &stat); err != nil {
				return err
			}
			if path == staging {
				disk = uint64(stat.Dev)
			} else if uint64(stat.Dev) != disk {
				return invalid(path, errors.New("is on another disk"))
			}
			return nil
		})
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		err = os.RemoveAll(staging)
	}
	if err != nil {
		return invalid(staging, err)
	}
	return nil
}

// copyFile copies a file's content to a new one that only the user can access.
func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return invalid(from, err)
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return invalid(to, err)
	}
	_, err = io.Copy(out, in)
	if err := errors.Join(err, out.Close()); err != nil {
		return invalid(to, err)
	}
	return nil
}

// copyChecked copies a file to a new one, flushes it, and checks that it reads
// back the same.
func copyChecked(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return invalid(from, err)
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return invalid(to, err)
	}
	read := sha256.New()
	_, err = io.Copy(out, io.TeeReader(in, read))
	if err := errors.Join(err, out.Close()); err != nil {
		return invalid(to, err)
	}
	if err := flush(to); err != nil {
		return err
	}
	runPoint("written", to)
	back, err := os.Open(to)
	if err != nil {
		return invalid(to, err)
	}
	defer back.Close()
	written := sha256.New()
	if _, err := io.Copy(written, back); err != nil {
		return invalid(to, err)
	}
	if !bytes.Equal(read.Sum(nil), written.Sum(nil)) {
		return invalid(to, errors.New("didn't read back as written"))
	}
	crashPoint()
	return nil
}

// writeFile makes a new file with the content of one that is added, flushes it,
// and checks that it reads back the same.
func writeFile(path string, file NewFile, content Content) error {
	data, err := content(file.Data)
	if err != nil {
		return err
	}
	if NewData(data, "").Hash != file.Data.Hash {
		return invalid(path, errors.New("what it is made from changed"))
	}
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return invalid(path, err)
	}
	_, err = out.Write(data)
	if err := errors.Join(err, out.Close()); err != nil {
		return invalid(path, err)
	}
	if err := flush(path); err != nil {
		return err
	}
	runPoint("written", path)
	back, err := os.ReadFile(path)
	if err != nil {
		return invalid(path, err)
	}
	if !bytes.Equal(data, back) {
		return invalid(path, errors.New("didn't read back as written"))
	}
	return nil
}

// keepMode gives a copy the permissions of the file that it is to replace.
func keepMode(original, copied string) error {
	info, err := os.Lstat(original)
	if err != nil {
		return invalid(original, err)
	}
	mode := info.Mode() &
		(fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
	if err := os.Chmod(copied, mode); err != nil {
		return invalid(copied, err)
	}
	return nil
}

// publish renames a finished file over the one that it replaces.
func publish(staged, path string) error {
	if err := os.Rename(staged, path); err != nil {
		return invalid(path, err)
	}
	crashPoint()
	return flush(filepath.Dir(path))
}

// writeSmall replaces a small file in an item's .jeeves folder, which has the
// old content or the new one whenever the write is cut short. The staging
// folder has to exist.
func writeSmall(item, path string, text []byte) error {
	staged := filepath.Join(stagingDir(item), "text")
	if err := os.WriteFile(staged, text, 0o644); err != nil {
		return invalid(staged, err)
	}
	replaced, err := exists(path)
	if err != nil {
		return invalid(path, err)
	}
	if replaced {
		if err := keepMode(path, staged); err != nil {
			return err
		}
	}
	if err := flush(staged); err != nil {
		return err
	}
	crashPoint()
	return publish(staged, path)
}

// isJunk says whether a file is one that systems create by themselves.
func isJunk(name string) bool {
	return strings.HasPrefix(name, "._") ||
		slices.ContainsFunc(
			[]string{".DS_Store", "Thumbs.db", "desktop.ini"},
			func(junk string) bool { return strings.EqualFold(junk, name) })
}

// removeEmpty removes a folder if it is empty apart from junk. A link to a
// folder isn't one.
func removeEmpty(folder string) error {
	info, err := os.Lstat(folder)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("not a folder")
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !isJunk(entry.Name()) {
			return errors.New("folder isn't empty")
		}
	}
	for _, entry := range entries {
		// macOS removes some of it by itself.
		err := os.Remove(filepath.Join(folder, entry.Name()))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return os.Remove(folder)
}
