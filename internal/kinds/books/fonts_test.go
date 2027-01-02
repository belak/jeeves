package books

import (
	"testing"

	"github.com/alecthomas/assert/v2"
)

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
