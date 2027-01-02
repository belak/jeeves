package books

// What books add to synced libraries: KEPUBs, which Kobo's own reader handles
// better than EPUBs. kepubify makes them, and what it makes is checked.

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/belak/jeeves/internal/core"
)

var (
	_ core.Syncer         = Kind{}
	_ core.SyncConversion = kepub{}
)

const (
	kepubify    = "kepubify"
	kepubFormat = "kepub"
	// kepubExtension is the one by which a Kobo knows KEPUBs.
	kepubExtension = ".kepub.epub"
	// blankPage is a page that kepubify can add in front, since a Kobo gets the
	// layout of some books' first page wrong.
	blankPage = "kepubify-titlepage-dummy.xhtml"
)

// SyncFormats lists what books can be converted to.
func (Kind) SyncFormats() []string { return []string{kepubFormat} }

// SyncSettings is empty, since books have none.
func (Kind) SyncSettings() []core.SyncSetting { return nil }

// Syncing checks the settings of a synced library.
func (Kind) Syncing(
	convert string, settings map[string]any,
) (core.Target, error) {
	if convert != "" && convert != kepubFormat {
		return core.Target{}, errors.New("convert must be: " + kepubFormat)
	}
	for _, name := range slices.Sorted(maps.Keys(settings)) {
		return core.Target{}, fmt.Errorf("[sync] unknown key: %s", name)
	}
	// Also for plain copies, which can be of KEPUBs and keep their extension.
	return core.Target{Conversion: kepub{converts: convert != ""}}, nil
}

// kepub converts EPUBs, unless they are only copied.
type kepub struct{ converts bool }

// Extension says that EPUBs become KEPUBs, which stay as they are.
func (k kepub) Extension(name string) (string, bool) {
	name = strings.ToLower(name)
	if strings.HasSuffix(name, kepubExtension) {
		return kepubExtension, false
	}
	if k.converts && filepath.Ext(name) == ".epub" {
		return kepubExtension, true
	}
	return filepath.Ext(name), false
}

// Ready looks for kepubify.
func (kepub) Ready() error {
	if _, err := exec.LookPath(kepubify); err != nil {
		return fmt.Errorf("converting needs kepubify: %w", err)
	}
	return nil
}

// Check refuses what couldn't be written afterwards. Kobo's markup adds little
// to the size.
func (kepub) Check(path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	book, err := openEPUB(path)
	if err != nil {
		return 0, err
	}
	defer book.close()
	if !book.isCurrent() {
		return 0, errors.New("only EPUB 3 can be converted, so import the " +
			"book again")
	}
	return info.Size(), nil
}

// Convert makes a KEPUB with the same text and links.
func (kepub) Convert(from, to string) error {
	original, err := openEPUB(from)
	if err != nil {
		return err
	}
	defer original.close()
	before, err := original.outline()
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp(filepath.Dir(to), "convert-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	made := filepath.Join(work, "book"+kepubExtension)
	if err := runKepubify(made, from); err != nil {
		return err
	}
	if err := checkKEPUB(made, before); err != nil {
		return err
	}
	return os.Rename(made, to)
}

func runKepubify(made, from string) error {
	cmd := exec.Command(kepubify, "-o", made, from)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// Only the last line says what went wrong.
		lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
		return fmt.Errorf("kepubify failed: %w: %s",
			err, strings.TrimSpace(lines[len(lines)-1]))
	}
	if _, err := os.Stat(made); err != nil {
		return errors.New("kepubify made nothing")
	}
	return nil
}

// checkKEPUB compares what kepubify made with the book that it is from.
func checkKEPUB(path string, before outline) error {
	result, err := openEPUB(path)
	if err != nil {
		return fmt.Errorf("what kepubify made can't be read: %w", err)
	}
	defer result.close()
	if !result.isKEPUB() {
		return errors.New("kepubify didn't add Kobo's markup")
	}
	after, err := result.outline()
	if err != nil {
		return fmt.Errorf("what kepubify made can't be read: %w", err)
	}
	if len(after.chapters) == len(before.chapters)+1 &&
		strings.HasSuffix(after.chapters[0].name, blankPage) {
		after.chapters = after.chapters[1:]
	}
	return before.compare(after, kepubify)
}
