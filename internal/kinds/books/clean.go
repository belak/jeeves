package books

// Making clean EPUB 3s of what import is given, which wooster does. What it
// makes is checked, since nothing else here can handle other books. Without
// wooster, a book has to pass that check as it is.

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"slices"
	"strings"
)

const wooster = "wooster"

// Clean has wooster make a clean EPUB 3, unless the book is one.
func (Kind) Clean(from, to string) ([]string, error) {
	if _, err := exec.LookPath(wooster); err != nil {
		if err := checkClean(from); err != nil {
			return nil, fmt.Errorf(
				"%w, and wooster, which might fix that, isn't on the PATH", err)
		}
		return nil, nil
	}
	// It finds something exactly if it prints something. What is in a locked
	// book only shows once it is unlocked.
	found, err := runWooster(from, "--check", from)
	if err != nil && found == "" {
		return nil, err
	}
	made := from
	var fixed []string
	if found != "" {
		if _, err := runWooster(from, from, "-o", to); err != nil {
			return nil, err
		}
		made, fixed = to, strings.Split(found, "\n")
	}
	if err := checkClean(made); err != nil {
		return nil, fmt.Errorf("%w, also after wooster", err)
	}
	return fixed, nil
}

// runWooster returns what it prints.
func runWooster(book string, args ...string) (string, error) {
	cmd := exec.Command(wooster, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
		for i, line := range lines {
			line = strings.TrimPrefix(line, "wooster: ")
			lines[i] = strings.TrimPrefix(line, book+": ")
		}
		err = fmt.Errorf("wooster failed: %w: %s", err, strings.Join(lines, "; "))
	}
	return strings.TrimSpace(stdout.String()), err
}

// checkClean refuses a book that isn't a plain EPUB 3.
func checkClean(path string) error {
	book, err := openEPUB(path)
	if err != nil {
		return err
	}
	defer book.close()
	if err := book.checkOpen(); err != nil {
		return err
	}
	files, _, err := book.encryption()
	switch {
	case err != nil:
		return err
	case len(files) > 0:
		return errors.New("has obfuscated fonts")
	case !book.isCurrent():
		return errors.New("isn't an EPUB 3")
	case book.isKEPUB():
		return errors.New("has Kobo's markup")
	}
	return nil
}

// pages are the items that hold markup, which aren't all in the reading order.
func (b *book) pages() []manifestItem {
	return slices.DeleteFunc(slices.Clone(b.document.items),
		func(item manifestItem) bool {
			return !strings.Contains(item.mediaType, "html")
		})
}

// isKEPUB says whether a book has any of what Kobo adds for its reader. A page
// that can't be read counts as having none.
func (b *book) isKEPUB() bool {
	if slices.ContainsFunc(b.document.items, func(item manifestItem) bool {
		return path.Base(item.href) == "kobo.js"
	}) {
		return true
	}
	return slices.ContainsFunc(b.pages(), func(item manifestItem) bool {
		data, err := b.read(b.resolve(item.href))
		if err != nil {
			return false
		}
		decoder := newDecoder(data)
		for {
			token, err := decoder.Token()
			if err != nil {
				return false
			}
			if start, ok := token.(xml.StartElement); ok && isKoboMarkup(start) {
				return true
			}
		}
	})
}

func isKoboMarkup(start xml.StartElement) bool {
	id := attr(start.Attr, "id")
	switch start.Name.Local {
	case "span":
		return slices.Contains(
			strings.Fields(attr(start.Attr, "class")), "koboSpan")
	case "div":
		return id == "book-columns" || id == "book-inner"
	case "style":
		return id == "kobostylehacks" || id == "koboSpanStyle"
	case "script":
		return path.Base(attr(start.Attr, "src")) == "kobo.js"
	}
	return false
}

func isNCX(item manifestItem) bool {
	return item.mediaType == "application/x-dtbncx+xml"
}
