package core

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
)

// Value is one field's value: Text, Int, Bool, List, or Data. Nil is no value.
type Value interface {
	// empty says whether this is the same as having no value.
	empty() bool
}

type (
	Text string
	Int  int64
	Bool bool
	// List also stands for a cleared field of any type when it is empty.
	List []string
)

// Data is content, such as a picture, that is compared by its hash. It doesn't
// hold the content, since plans of whole libraries are kept in memory.
type Data struct {
	Hash  ContentHash
	Label string // what a review shows, such as "600x600 JPEG, 81234 bytes"
	// Of is set on a copy, to the hash of what it looks the same as.
	Of ContentHash
}

// NewData describes content.
func NewData(content []byte, label string) Data {
	hash := fmt.Sprintf("sha256:%x", sha256.Sum256(content))
	return Data{Hash: ContentHash(hash), Label: label}
}

func (t Text) empty() bool { return t == "" }
func (Int) empty() bool    { return false }
func (b Bool) empty() bool { return !bool(b) } // Files leave out a false flag.
func (l List) empty() bool { return len(l) == 0 }
func (Data) empty() bool   { return false }

func isEmpty(v Value) bool { return v == nil || v.empty() }

func valuesEqual(a, b Value) bool {
	first, aList := a.(List)
	second, bList := b.(List)
	if aList || bList {
		return aList && bList && slices.Equal(first, second)
	}
	if first, ok := a.(Data); ok {
		second, ok := b.(Data)
		return ok && first.Hash == second.Hash
	}
	return a == b
}

// Fields holds field values by name.
type Fields map[string]Value

// FileKey is the label the lockfile and overrides use for a file.
type FileKey string

// ContentHash has a prefix saying how it was made, as in "flac-md5:6030...".
type ContentHash string

func parseContentHash(s string) (ContentHash, bool) {
	method, digest, ok := strings.Cut(s, ":")
	isNotHex := func(r rune) bool {
		return !strings.ContainsRune("0123456789abcdef", r)
	}
	if !ok || method == "" || digest == "" ||
		strings.ContainsFunc(digest, isNotHex) {
		return "", false
	}
	return ContentHash(s), true
}

// Item is one folder with one metadata entry.
type Item struct {
	Path   string // the folder, relative to the library
	Fields Fields
	Files  []File
}

// File is one of an item's managed files.
type File struct {
	Key  FileKey
	Name string
	// Fields win over the item's, and an empty one hides the item's.
	Fields Fields
	// Extra is what the file holds outside the schema.
	Extra []Extra
}

// Extra is a tag or picture that no field holds.
type Extra struct {
	Name  string
	Value Value
}

// Value is the value that applies to a file: its own, or else the item's.
func (i *Item) Value(file *File, name string) Value {
	v, ok := file.Fields[name]
	if !ok {
		v = i.Fields[name]
	}
	if isEmpty(v) {
		return nil
	}
	return v
}
