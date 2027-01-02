package books

// Telling protected books from those that only have obfuscated fonts.

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

const encryptionPath = "META-INF/encryption.xml"

// obfuscations are the two methods that scramble the start of a font with a key
// made from an identifier of the book. This isn't DRM.
var obfuscations = []string{
	"http://www.idpf.org/2008/embedding",
	"http://ns.adobe.com/pdf/enc#RC",
}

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
		return !slices.Contains(obfuscations, file.method)
	})
	if keys || unknown {
		return protected
	}
	return nil
}
