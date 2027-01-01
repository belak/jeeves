package core

// Content from outside an item's folder that a Completer can use: a file that
// the user chose, or one that the metadata source has.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// Offer is content from outside the folder.
type Offer struct {
	From string // what a review calls where it is from
	Path string // the file that the user chose, resolved
	Read func() ([]byte, error)
}

// Supplier is a Source that can have content for an item besides its values,
// such as a picture.
type Supplier interface {
	// Wants says whether to ask for it, for this folder and these settings.
	Wants(folder Folder, settings Settings) bool
	// Supply downloads what the entry has, or returns nil if it has nothing.
	Supply(id string) (*Supply, error)
	// Supplying says what Supply does, e.g. "checking X for a cover".
	Supplying() string
}

// Supply is what a Supplier downloaded.
type Supply struct {
	From    string
	Content []byte
}

// Chooser is a kind that takes a file that the user chose for a new item,
// such as a cover.
type Chooser interface {
	// CheckChoice refuses content that can't be used.
	CheckChoice(content []byte) error
	// AllowsChoice refuses settings that have no use for one.
	AllowsChoice(settings Settings) error
}

// asked is what asking a Supplier gave. It is kept from the review until the
// changes are applied, so that what was shown is what is written.
type asked struct {
	offer *Offer
	err   error
}

// ask gets what the source has for an entry, and keeps it for later.
func (l *Library) ask(supplier Supplier, id string) asked {
	supply, err := supplier.Supply(id)
	if err != nil || supply == nil {
		return asked{err: err}
	}
	read, err := l.store(supply.Content)
	if err != nil {
		return asked{err: fmt.Errorf("can't store a download: %w", err)}
	}
	return asked{offer: &Offer{From: supply.From, Read: read}}
}

// spool is a temporary file without a name, so that a stopped run leaves
// nothing behind. One holds every download of a run.
type spool struct {
	file *os.File
	size int64
}

// store keeps content out of memory, and returns how to read it back.
func (l *Library) store(content []byte) (func() ([]byte, error), error) {
	if l.spool.file == nil {
		file, err := os.CreateTemp("", "jeeves-*")
		if err != nil {
			return nil, err
		}
		if err := os.Remove(file.Name()); err != nil {
			return nil, errors.Join(err, file.Close())
		}
		l.spool.file = file
	}
	file, at, size := l.spool.file, l.spool.size, len(content)
	if _, err := file.WriteAt(content, at); err != nil {
		return nil, err
	}
	l.spool.size += int64(size)
	return func() ([]byte, error) {
		out := make([]byte, size)
		if _, err := file.ReadAt(out, at); err != nil && err != io.EOF {
			return nil, fmt.Errorf("reading a download: %w", err)
		}
		return out, nil
	}, nil
}

// ReadChoice reads a file that the user chose for a new item. It is only read
// once, so what is approved is what is used. If the overrides can't be edited
// any more, the library's settings have to allow it already.
func (l *Library) ReadChoice(
	chooser Chooser, path string, editable bool,
) (*Offer, error) {
	resolved, err := resolve(path)
	if err != nil {
		return nil, err
	}
	if err := refuseSyncedAbove(filepath.Dir(resolved)); err != nil {
		return nil, err
	}
	// A pipe would otherwise be waited for.
	file, err := os.OpenFile(resolved, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, invalid(path, errors.Unwrap(err))
	}
	defer file.Close()
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errNotRegular
	}
	if err != nil {
		return nil, invalid(path, err)
	}
	content, err := io.ReadAll(file)
	if err != nil {
		return nil, invalid(path, err)
	}
	if !editable {
		settings := l.Kind.Schema().settings(l.normalize)
		if err := chooser.AllowsChoice(settings); err != nil {
			return nil, invalid(path, err)
		}
	}
	if err := chooser.CheckChoice(content); err != nil {
		return nil, invalid(path, err)
	}
	return &Offer{From: path, Path: resolved, Read: func() ([]byte, error) {
		return content, nil
	}}, nil
}
