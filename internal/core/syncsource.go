package core

// The library that is synced from.

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"golang.org/x/text/unicode/norm"
)

// openSource opens the library that is synced from.
func (l *Library) openSource(
	from string, kinds map[string]Kind,
) (*Library, error) {
	path, err := resolve(from)
	if err != nil {
		return nil, invalid(from,
			errors.New("the library that is synced from isn't there"))
	}
	if err := checkApart(l.Root, path); err != nil {
		return nil, err
	}
	source, err := openRoot(path, kinds)
	if err != nil {
		return nil, err
	}
	switch {
	case source.kindName != l.kindName:
		err = fmt.Errorf("is a %s library, not a %s one",
			source.kindName, l.kindName)
	case source.Synced != nil:
		err = errors.New("syncing from a synced library doesn't work yet")
	}
	if err != nil {
		return nil, invalid(source.Root, err)
	}
	source.Progress = l.Progress
	return source, nil
}

// walkSource finds the items of the other library, and which of them
// include and exclude choose.
func (s *Sync) walkSource() (Found, []string, error) {
	root := s.source.Root
	w := walk{apart: true}
	if err := s.source.walk("", "", &w); err != nil {
		return Found{}, nil, err
	}
	if w.inner != "" {
		return Found{}, nil, invalid(filepath.Join(root, w.inner),
			fmt.Errorf("is an item inside another one, %s", w.outer))
	}
	if len(w.Items) == 0 {
		return Found{}, nil, invalid(root, errors.New("has no items"))
	}
	settings := s.library.Synced
	for _, folder := range slices.Concat(settings.Include, settings.Exclude) {
		if !slices.ContainsFunc(w.Items, func(item string) bool {
			return within(norm.NFC.String(item), folder)
		}) {
			s.Warnings = append(s.Warnings,
				"matches no item in the library synced from: "+folder)
		}
	}
	var chosen []string
	for _, item := range w.Items {
		name := norm.NFC.String(item)
		in := func(folder string) bool { return within(name, folder) }
		if (len(settings.Include) == 0 ||
			slices.ContainsFunc(settings.Include, in)) &&
			!slices.ContainsFunc(settings.Exclude, in) {
			chosen = append(chosen, item)
		}
	}
	return w.Found, chosen, nil
}

// wantedItems works out what each of the items should be here.
func (s *Sync) wantedItems(chosen []string) ([]*wanted, []error) {
	results := make([]*wanted, len(chosen))
	problems := make([]error, len(chosen))
	_ = atOnce(len(chosen), func(i int) error {
		results[i], problems[i] = s.wantedItem(chosen[i])
		return nil
	})
	return results, problems
}

func (s *Sync) wantedItem(item string) (*wanted, error) {
	g, err := shareItem(filepath.Join(s.source.Root, item))
	if err != nil {
		return nil, err
	}
	defer g.Close()
	return s.library.wantedFrom(s.source, item)
}

func (s *Sync) warn(w *wanted) {
	for _, warning := range w.warnings {
		s.Warnings = append(s.Warnings, warning+": "+w.source)
	}
}
