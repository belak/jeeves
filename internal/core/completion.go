package core

import "errors"

// complete lets a kind fill in its desired fields and sidecar files.
func (l *Library) complete(
	item *Item, name string, folder Folder, settings Settings,
) (Completion, error) {
	completer, ok := l.Kind.(Completer)
	if !ok {
		return Completion{}, nil
	}
	folder.Cache = memoNotes{l.notes, l.cache}
	folder.Progress = l.progress
	completion, err := completer.Complete(item, folder, settings)
	if err != nil {
		var overridable *OverridableError
		if errors.As(err, &overridable) {
			return Completion{}, &OverridableError{about(name, overridable.Err)}
		}
		return Completion{}, about(name, err)
	}
	return completion, nil
}

// about names what an error is about, unless it says so itself.
func about(name string, err error) error {
	var problem *InvalidError
	if errors.As(err, &problem) {
		return err
	}
	return invalid(name, err)
}

// progress reports slow work.
func (l *Library) progress(message string) {
	if l.Progress != nil {
		l.Progress(message)
	}
}
