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
	if source.kindName != l.kindName {
		return nil, invalid(source.Root, fmt.Errorf(
			"is a %s library, not a %s one", source.kindName, l.kindName))
	}
	source.Progress = l.Progress
	source.readOnly = true
	return source, nil
}

// findItems finds the items of the other library.
func (s *Sync) findItems() (Found, error) {
	if s.source.Synced != nil {
		return s.readMiddle()
	}
	w := walk{apart: true}
	if err := s.source.walk("", "", &w); err != nil {
		return Found{}, err
	}
	if w.inner != "" {
		return Found{}, invalid(filepath.Join(s.source.Root, w.inner),
			fmt.Errorf("is an item inside another one, %s", w.outer))
	}
	return w.Found, nil
}

// readMiddle finds the items of a synced library, which its manifests say.
// Those that can't be read could be of any item.
func (s *Sync) readMiddle() (Found, error) {
	all, broken, _, err := s.source.manifests()
	if err != nil {
		return Found{}, err
	}
	s.middle = map[string]*manifest{}
	twice := map[string]bool{}
	for _, m := range all {
		key := norm.NFC.String(m.path)
		if other := s.middle[key]; other != nil {
			twice[key] = true
			broken = append(broken, invalid(
				manifestPath(s.source.Root, m.id),
				fmt.Errorf("is of the same folder as %d.toml, so run "+
					"`jeeves sync` there first", other.id)))
			continue
		}
		s.middle[key] = m
	}
	var out Found
	for key, m := range s.middle {
		if !twice[key] {
			out.Items = append(out.Items, m.path)
		}
	}
	slices.SortFunc(out.Items, comparePaths)
	for _, err := range broken {
		var one *InvalidError
		if errors.As(err, &one) {
			name, relErr := filepath.Rel(s.source.Root, one.Path)
			if relErr != nil {
				name = one.Path
			}
			out.Unreadable = append(out.Unreadable, name)
		}
	}
	if len(out.Items) == 0 && len(broken) > 0 {
		return Found{}, broken[0]
	}
	s.Errors = append(s.Errors, broken...)
	return out, nil
}

// walkSource finds the items of the other library, and which of them
// include and exclude choose.
func (s *Sync) walkSource() (Found, []string, error) {
	found, err := s.findItems()
	if err != nil {
		return Found{}, nil, err
	}
	if len(found.Items) == 0 {
		return Found{}, nil, invalid(s.source.Root, errors.New("has no items"))
	}
	settings := s.library.Synced
	for _, folder := range slices.Concat(settings.Include, settings.Exclude) {
		if !slices.ContainsFunc(found.Items, func(item string) bool {
			return within(norm.NFC.String(item), folder)
		}) {
			s.Warnings = append(s.Warnings,
				"matches no item in the library synced from: "+folder)
		}
	}
	var chosen []string
	for _, item := range found.Items {
		name := norm.NFC.String(item)
		in := func(folder string) bool { return within(name, folder) }
		if (len(settings.Include) == 0 ||
			slices.ContainsFunc(settings.Include, in)) &&
			!slices.ContainsFunc(settings.Exclude, in) {
			chosen = append(chosen, item)
		}
	}
	return found, chosen, nil
}

// wantedItems works out what each of the items should be here.
func (s *Sync) wantedItems(chosen []string) ([]*wanted, []error) {
	results := make([]*wanted, len(chosen))
	problems := make([]error, len(chosen))
	_ = atOnce(len(chosen), func(i int) error {
		release, err := s.hold(chosen[i])
		if err == nil {
			defer release()
			results[i], err = s.wantedNow(chosen[i])
		}
		problems[i] = err
		return nil
	})
	return results, problems
}

// hold keeps an item of the other library from changing until the result is
// called. One that is synced is held as a whole.
func (s *Sync) hold(item string) (func(), error) {
	if s.source.Synced != nil {
		return func() {}, nil
	}
	g, err := shareItem(filepath.Join(s.source.Root, item))
	if err != nil {
		return nil, err
	}
	return g.Close, nil
}

// wantedNow works out an item of the other library, which the caller holds.
func (s *Sync) wantedNow(item string) (*wanted, error) {
	if s.source.Synced != nil {
		return s.library.wantedFromManifest(
			s.source, s.middle[norm.NFC.String(item)])
	}
	return s.library.wantedFrom(s.source, item)
}

func (s *Sync) warn(w *wanted) {
	for _, warning := range w.warnings {
		s.Warnings = append(s.Warnings, warning+": "+w.source)
	}
}
