package core

// Measuring files, which is slow, and so is only done once for the same audio.

import (
	"cmp"
	"crypto/md5"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// sounds identifies the audio of a file, for the cache.
func sounds(hash ContentHash, shape string) string {
	return string(hash) + " " + shape
}

// sortSounds returns the order in which measurements of these files are kept,
// which doesn't depend on their names, and the key for them.
func sortSounds(files []string) ([]int, string) {
	order := make([]int, len(files))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Compare(files[a], files[b])
	})
	sorted := slices.Sorted(slices.Values(files))
	sum := md5.Sum([]byte(strings.Join(sorted, "\n")))
	return order, fmt.Sprintf("%x", sum)
}

// keep caches the measurements of files, for this run and later ones.
func (l *Library) keep(files []string, found []Measurement) {
	order, key := sortSounds(files)
	sorted := make([]Measurement, len(found))
	for i, at := range order {
		sorted[i] = found[at]
	}
	l.measured.Store(key, sorted)
	l.cache.saveMeasured(key, sorted)
}

func (l *Library) recall(files []string) ([]Measurement, bool) {
	order, key := sortSounds(files)
	var sorted []Measurement
	if kept, ok := l.measured.Load(key); ok {
		sorted = kept.([]Measurement)
	} else {
		sorted = l.cache.loadMeasured(key)
	}
	if len(sorted) != len(files) {
		return nil, false
	}
	out := make([]Measurement, len(files))
	for i, at := range order {
		if len(sorted[i]) == 0 {
			return nil, false
		}
		out[at] = sorted[i]
	}
	return out, true
}

// complete sets the measured fields of an item, whose files have these sounds
// and are at these paths. It measures them if that isn't cached. name is what
// an error that names no file is about.
func (l *Library) complete(
	item *Item, name string, files, paths []string, settings Settings,
) error {
	completer, ok := l.Kind.(Completer)
	if !ok {
		return nil
	}
	found, ok := l.recall(files)
	if !ok {
		l.progress("measuring " + escape(item.Path))
		var err error
		if found, err = completer.Measure(paths); err != nil {
			var problem *InvalidError
			if errors.As(err, &problem) {
				return err
			}
			return invalid(name, err)
		}
		l.keep(files, found)
	}
	completer.Complete(item, found, settings)
	return nil
}

// progress reports slow work.
func (l *Library) progress(message string) {
	if l.Progress != nil {
		l.Progress(message)
	}
}
