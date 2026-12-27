package core

// What a kind can add to its synced libraries.

// Syncer is a kind whose synced libraries can convert files or have settings
// of their own. Only these can be synced yet.
type Syncer interface {
	// SyncFormats lists what convert can be.
	SyncFormats() []string
	// SyncSettings lists the kind's settings in [sync].
	SyncSettings() []SyncSetting
	// Syncing checks convert, which is "" if files are copied, and the kind's
	// settings.
	Syncing(convert string, settings map[string]any) (Target, error)
}

// SyncSetting is one that a new library offers as a comment.
type SyncSetting struct {
	Name, Example, Help string
}

// Target is what the settings of one synced library make of an item.
type Target interface {
	// Extension returns that of the file made from one with this name, and
	// whether it is converted.
	Extension(name string) (string, bool)
	// Ready says whether what converting needs is there.
	Ready() error
	// Check refuses a file that can't be converted, and returns about how
	// large the one made from it gets.
	Check(path string) (int64, error)
	// Convert makes a new file at to with the audio of from, and checks it.
	Convert(from, to string) error
	// Adapt fits an item to the settings. It returns the files to put beside
	// the item's own, and the content of the Data in those and in the fields.
	Adapt(item *Item, content Content, notes Notes) (
		[]NewFile, Content, error)
	// Content reads what a file holds that data describes.
	Content(path string, data Data) ([]byte, error)
	// Write is like Writer.Write, for the file made from the one at source.
	Write(path, source string, fields Fields, extra []Extra,
		content Content) error
}
