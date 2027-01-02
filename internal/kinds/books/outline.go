package books

// What converting a book mustn't change: the text of its chapters, and where
// its links lead.

import (
	"bytes"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// outline is the text and the links of a book.
type outline struct {
	chapters []chapter
	// broken are the links that lead nowhere, also those of pages that aren't
	// chapters.
	broken map[string]bool
}

type chapter struct {
	name  string
	sum   [sha256.Size]byte
	links []string
}

// page is what the links in and to a page need to be known for.
type page struct {
	links []string
	ids   map[string]bool
}

func (b *book) outline() (outline, error) {
	pages := map[string]page{}
	names := map[string]string{} // by the items' ids
	for _, item := range b.document.items {
		name := b.resolve(item.href)
		names[item.id] = name
		if !strings.Contains(item.mediaType, "html") && !isNCX(item) &&
			!slices.Contains(b.document.spine, item.id) ||
			isImage(item) || !b.has(name) {
			continue
		}
		data, err := b.read(name)
		if err != nil {
			return outline{}, err
		}
		found, err := readPage(name, data)
		switch {
		case err == nil:
			pages[name] = found
		case slices.Contains(b.document.spine, item.id):
			return outline{}, fmt.Errorf("%s: %w", name, err)
		}
	}

	out := outline{broken: map[string]bool{}}
	for _, page := range pages {
		for _, link := range page.links {
			file, fragment, _ := strings.Cut(link, "#")
			target, read := pages[file]
			if !b.has(file) || read && fragment != "" && !target.ids[fragment] {
				out.broken[link] = true
			}
		}
	}
	for _, id := range b.document.spine {
		found, ok := pages[names[id]]
		if !ok {
			continue
		}
		data, err := b.read(names[id])
		if err != nil {
			return outline{}, err
		}
		sum := sha256.New()
		if _, err := writeText(lossless{sum}, data); err != nil {
			return outline{}, fmt.Errorf("%s: %w", names[id], err)
		}
		one := chapter{name: names[id], links: found.links}
		sum.Sum(one.sum[:0])
		out.chapters = append(out.chapters, one)
	}
	return out, nil
}

// lossless leaves out the characters that stand for text which was lost before,
// since kepubify removes them.
type lossless struct{ out io.Writer }

func (w lossless) Write(text []byte) (int, error) {
	_, err := w.out.Write(bytes.ReplaceAll(text, []byte("\ufffd"), nil))
	return len(text), err
}

// compare returns what a program did to a book that it shouldn't have.
func (o outline) compare(after outline, program string) error {
	if !slices.EqualFunc(o.chapters, after.chapters,
		func(a, b chapter) bool { return a.name == b.name }) {
		return errors.New(program + " changed the order of the chapters")
	}
	for i, was := range o.chapters {
		now := after.chapters[i]
		if was.sum != now.sum {
			return errors.New(program + " changed the text of " + was.name)
		}
		// Those that led nowhere can have been repaired.
		if !slices.EqualFunc(was.links, now.links, func(a, b string) bool {
			return a == b || o.broken[a]
		}) {
			return errors.New(program + " changed the links of " + was.name)
		}
	}
	// Publishers' books can have some already.
	var broken []string
	for link := range after.broken {
		if !o.broken[link] {
			broken = append(broken, link)
		}
	}
	if len(broken) > 0 {
		return errors.New(program + " broke a link to " + slices.Min(broken))
	}
	return nil
}

var hasScheme = regexp.MustCompile(`^(?:[a-zA-Z][a-zA-Z0-9+.-]*:|//)`)

// readPage finds the links to other files of the book in a page, and its IDs.
// Styles and scripts don't count, since converting removes Kobo's.
func readPage(name string, data []byte) (page, error) {
	out := page{ids: map[string]bool{}}
	decoder := newDecoder(data)
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return page{}, err
		}
		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		element := start.Name.Local
		out.ids[attr(start.Attr, "id")] = true
		if element == "a" {
			out.ids[attr(start.Attr, "name")] = true
		}
		if slices.Contains([]string{"link", "script", "base"}, element) {
			continue
		}
		for _, source := range []string{"href", "src"} {
			link := strings.TrimSpace(attr(start.Attr, source))
			if link == "" || hasScheme.MatchString(link) {
				continue
			}
			target := name
			if !strings.HasPrefix(link, "#") {
				target = resolve(name, link)
			}
			if _, fragment, ok := strings.Cut(link, "#"); ok {
				if plain, err := url.PathUnescape(fragment); err == nil {
					fragment = plain
				}
				target += "#" + fragment
			}
			out.links = append(out.links, target)
		}
	}
}
