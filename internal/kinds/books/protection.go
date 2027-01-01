package books

// Telling protected books from those that only have obfuscated fonts, and
// restoring those.

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

const (
	encryptionPath = "META-INF/encryption.xml"
	// maxFontBytes is the most to read of one font.
	maxFontBytes = 64 << 20
)

// obfuscations are the two methods that scramble the start of a font with a key
// made from an identifier of the book. This isn't DRM.
var obfuscations = map[string]struct {
	length int
	key    func(identifier string) []byte // nil if it can't be one
}{
	"http://www.idpf.org/2008/embedding": {1040, func(id string) []byte {
		key := sha1.Sum([]byte(id))
		return key[:]
	}},
	"http://ns.adobe.com/pdf/enc#RC": {1024, func(id string) []byte {
		key, err := hex.DecodeString(
			strings.ReplaceAll(uuidShape.FindString(id), "-", ""))
		if err != nil || len(key) != 16 {
			return nil
		}
		return key
	}},
}

var uuidShape = regexp.MustCompile(
	`(?i)[0-9a-f]{8}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{12}`)

// encrypted is a file that encryption.xml names.
type encrypted struct{ method, name string }

// encryption lists what encryption.xml says is encrypted, and says whether it
// has keys of its own.
func (b *book) encryption() (files []encrypted, keys bool, err error) {
	if !b.has(encryptionPath) {
		return nil, false, nil
	}
	data, err := b.read(encryptionPath)
	if err != nil {
		return nil, false, err
	}
	var found struct {
		Keys  []struct{} `xml:"EncryptedKey"`
		Files []struct {
			Method struct {
				Algorithm string `xml:",attr"`
			} `xml:"EncryptionMethod"`
			Reference struct {
				URI string `xml:",attr"`
			} `xml:"CipherData>CipherReference"`
		} `xml:"EncryptedData"`
	}
	if err := newDecoder(data).Decode(&found); err != nil {
		return nil, false, fmt.Errorf("%s: %w", encryptionPath, err)
	}
	for _, file := range found.Files {
		// These are relative to the top of the archive.
		files = append(files, encrypted{file.Method.Algorithm,
			strings.TrimPrefix(resolve("", file.Reference.URI), "/")})
	}
	return files, len(found.Keys) > 0, nil
}

// checkOpen refuses a book that is protected, or only a preview.
func (b *book) checkOpen() error {
	protected := errors.New("is protected by DRM, which jeeves doesn't remove")
	for _, file := range b.archive.File {
		switch name := strings.ToLower(file.Name); {
		case name == "rights.xml" || name == "meta-inf/rights.xml":
			return protected
		case path.Base(name) == "kobo-locked.html":
			return errors.New("is only a preview from Kobo's store")
		}
	}
	files, keys, err := b.encryption()
	if err != nil {
		return err
	}
	unknown := slices.ContainsFunc(files, func(file encrypted) bool {
		_, known := obfuscations[file.method]
		return !known
	})
	if keys || unknown {
		return protected
	}
	return nil
}

// plainFonts returns the files to change so that no font is obfuscated, which
// are none if none is.
func (b *book) plainFonts() (map[string][]byte, error) {
	files, _, err := b.encryption()
	if err != nil || len(files) == 0 {
		return nil, err
	}
	out := map[string][]byte{encryptionPath: nil}
	for _, file := range files {
		if !b.has(file.name) {
			continue
		}
		data, err := b.readUpTo(file.name, maxFontBytes)
		if err != nil {
			return nil, err
		}
		if isFont(data) {
			continue // It says so, but isn't.
		}
		if out[file.name] = b.restore(data, file.method); out[file.name] == nil {
			return nil, fmt.Errorf("%s: is an obfuscated font, and none of the "+
				"book's identifiers restores it", file.name)
		}
	}
	return out, nil
}

// restore returns a font as it was before it was obfuscated, or nil.
func (b *book) restore(font []byte, method string) []byte {
	how := obfuscations[method]
	for _, id := range b.identities() {
		key := how.key(id)
		if key == nil {
			continue
		}
		out := slices.Clone(font)
		for i := range min(how.length, len(out)) {
			out[i] ^= key[i%len(key)]
		}
		if isFont(out) {
			return out
		}
	}
	return nil
}

// identities are what the key of a font can be made from, with the unique
// identifier first. Kobo replaces that one, so the others count too, and so do
// other ways to write them.
func (b *book) identities() []string {
	var out []string
	add := func(e element) {
		id := strings.Join(strings.Fields(e.text), "")
		bare := id
		for _, prefix := range []string{"urn:", "uuid:", "isbn:"} {
			if len(bare) > len(prefix) &&
				strings.EqualFold(bare[:len(prefix)], prefix) {
				bare = bare[len(prefix):]
			}
		}
		out = append(out, id, bare, "urn:uuid:"+bare, "urn:isbn:"+bare)
	}
	isUnique := func(e element) bool {
		return e.Local == "identifier" && e.attr("id") == b.document.unique
	}
	for _, e := range b.document.metadata {
		if isUnique(e) {
			add(e)
		}
	}
	for _, e := range b.document.metadata {
		if (e.Local == "identifier" || e.Local == "source") && !isUnique(e) {
			add(e)
		}
	}
	return out
}

func isFont(data []byte) bool {
	signatures := []string{
		"\x00\x01\x00\x00", "OTTO", "true", "ttcf", "wOFF", "wOF2"}
	return len(data) >= 4 && slices.Contains(signatures, string(data[:4]))
}
