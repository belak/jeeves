package core

// What a kind can add to its synced libraries.

// Syncer adds conversion or custom settings to a kind's synced libraries.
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

// Target adds optional operations to the default copy-and-write workflow.
type Target struct {
	Conversion SyncConversion
	// Adapt can modify the desired fields and add files beside the media.
	Adapt func(*Item, Content, Notes) ([]NewFile, Content, error)
	// Write can customize how metadata is written for this target.
	Write func(path, source string, fields Fields, extra []Extra, content Content) error
}

// SyncConversion describes the conversion selected for a synced library.
type SyncConversion interface {
	// Extension returns that of the file made from one with this name, and
	// whether it is converted.
	Extension(name string) (string, bool)
	// Ready says whether what converting needs is there.
	Ready() error
	// Check refuses a file that can't be converted, and returns about how
	// large the one made from it gets.
	Check(path string) (int64, error)
	// Convert makes a new file at to and checks the result.
	Convert(from, to string) error
}

// ContentReader retrieves embedded data from a managed file.
type ContentReader interface {
	Content(path string, data Data) ([]byte, error)
}
