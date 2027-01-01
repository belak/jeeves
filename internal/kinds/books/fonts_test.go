package books

import (
	"crypto/sha1"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

const (
	idpfMethod  = "http://www.idpf.org/2008/embedding"
	adobeMethod = "http://ns.adobe.com/pdf/enc#RC"
)

// plainFont starts as an OpenType font does.
var plainFont = "OTTO\x00\x0b" + strings.Repeat("glyphs ", 400)

func scrambled(font string, key []byte, length int) string {
	out := []byte(font)
	for i := range min(length, len(out)) {
		out[i] ^= key[i%len(key)]
	}
	return string(out)
}

func idpf(identifier string) string {
	key := sha1.Sum([]byte(identifier))
	return scrambled(plainFont, key[:], 1040)
}

func adobe(t *testing.T, uuid string) string {
	t.Helper()
	key, err := hex.DecodeString(strings.ReplaceAll(uuid, "-", ""))
	assert.NoError(t, err)
	return scrambled(plainFont, key, 1024)
}

func encryption(method, name string) [2]string {
	return [2]string{"META-INF/encryption.xml", `<encryption ` +
		`xmlns="urn:oasis:names:tc:opendocument:xmlns:container" ` +
		`xmlns:enc="http://www.w3.org/2001/04/xmlenc#"><enc:EncryptedData>` +
		`<enc:EncryptionMethod Algorithm="` + method + `"/><enc:CipherData>` +
		`<enc:CipherReference URI="` + name + `"/></enc:CipherData>` +
		`</enc:EncryptedData></encryption>`}
}

func withFont(metadata, method, font string) contents {
	return contents{metadata: metadata, chapters: []string{"Text"},
		manifest: `<item id="f" href="my%20font.otf" media-type="font/otf"/>`,
		files: [][2]string{{"OEBPS/my font.otf", font},
			encryption(method, "OEBPS/my%20font.otf")}}
}

func TestObfuscatedFontsAreRestored(t *testing.T) {
	t.Parallel()
	const uuid = "0b9f6c1e-6a5c-4d0b-8f43-0d7f6c1f9a11"
	for name, c := range map[string]contents{
		"the unique identifier, without white space": withFont(
			`<dc:identifier id="uid"> urn:isbn: 978 </dc:identifier>`,
			idpfMethod, idpf("urn:isbn:978")),
		// Kobo replaces the unique one.
		"an ISBN that Kobo moved": withFont(uid+
			`<dc:source>9780393339819</dc:source>`, idpfMethod, idpf("9780393339819")),
		"an ISBN that was written in another way": withFont(uid+
			`<dc:source>9780393339819</dc:source>`,
			idpfMethod, idpf("urn:isbn:9780393339819")),
		"Adobe's method": withFont(uid+`<dc:identifier opf:scheme="UUID">`+
			uuid+`</dc:identifier>`, adobeMethod, adobe(t, uuid)),
		"Adobe's method with the unique identifier": withFont(
			`<dc:identifier id="uid">urn:uuid:`+strings.ToUpper(uuid)+
				`</dc:identifier>`, adobeMethod, adobe(t, uuid)),
		"a font that is fine": withFont(uid, idpfMethod, plainFont),
	} {
		path := epub(t, c)
		_, err := Kind{}.Verify(path)
		assert.NoError(t, err, "%s", name)
		to := path + ".made"
		produce(t, path, to)
		_, texts := entries(t, to)
		assert.True(t, plainFont == texts["OEBPS/my font.otf"], "%s", name)
		_, still := texts["META-INF/encryption.xml"]
		assert.False(t, still, "%s", name)
	}
}

// produce converts a book, and leaves its metadata.
func produce(t *testing.T, from, to string) {
	t.Helper()
	format, err := Kind{}.ArchiveFormat(from)
	assert.NoError(t, err)
	assert.NoError(t, format.Produce(from, to, func(string) error { return nil }))
}

func TestAFontThatCannotBeRestored(t *testing.T) {
	t.Parallel()
	_, err := Kind{}.Verify(epub(t, withFont(uid, idpfMethod, idpf("other"))))
	assert.Error(t, err)
	assert.Equal(t, "OEBPS/my font.otf: is an obfuscated font, and none of the "+
		"book's identifiers restores it", err.Error())
}

func TestProtectedBooksAreRefused(t *testing.T) {
	t.Parallel()
	const (
		protected = "is protected by DRM, which jeeves doesn't remove"
		garbage   = "\x8a\x01\xffencrypted\x00\x9c"
	)
	with := func(files ...[2]string) contents {
		return contents{pages: []string{garbage}, files: files}
	}
	for name, c := range map[string]struct {
		book contents
		want string
	}{
		"Kobo's": {with([2]string{"rights.xml", "<rights><kdrm/></rights>"}), protected},
		"Adobe's": {with([2]string{"META-INF/rights.xml", "<rights/>"},
			encryption("http://www.w3.org/2001/04/xmlenc#aes128-cbc", "x")), protected},
		"an encrypted file": {contents{chapters: []string{"Text"}, files: [][2]string{
			encryption("http://www.w3.org/2001/04/xmlenc#aes256-cbc", "x")}}, protected},
		"a wrapped key": {contents{chapters: []string{"Text"}, files: [][2]string{
			{"META-INF/encryption.xml", "<encryption><EncryptedKey/></encryption>"},
		}}, protected},
		"a preview": {contents{chapters: []string{"Text"},
			files: [][2]string{{"kobo-locked.html", "<html/>"}}},
			"is only a preview from Kobo's store"},
		"no sign but its chapters": {with(), "OEBPS/text/chapter a.xhtml: isn't " +
			"readable as text, so the book is damaged or protected: "},
	} {
		_, err := Kind{}.Hash(epub(t, c.book))
		assert.Error(t, err, "%s", name)
		assert.Contains(t, err.Error(), c.want, "%s", name)
	}
}
