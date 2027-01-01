package core

// What sync does with one file.

// diskState is what is found where a file of the manifest should be.
type diskState int

const (
	diskGone diskState = iota
	// diskRecorded has the recorded size and time.
	diskRecorded
	// diskTouched has other ones, but the recorded content.
	diskTouched
	// diskOther has other content.
	diskOther
	// diskEdited has other content, but the ID of the recorded file.
	diskEdited
)

// situation is what is known of one file.
type situation struct {
	wanted bool // it is to be here
	known  bool // the manifest has it
	disk   diskState
	// remade means that the source content, or how it is made, changed.
	remade bool
	// differs means that the fields or pictures that it holds, or that the
	// manifest says it holds if it wasn't read, aren't the wanted ones.
	differs bool
}

type action int

const (
	keepFile  action = iota
	makeFile         // copied, converted, or added
	retagFile        // new tags, without encoding
	removeFile
	// changedFile is one that someone else changed, which is left alone.
	changedFile
)

// decide is the table of DESIGN.md. Renaming comes besides it.
func decide(s situation) action {
	present := s.known && s.disk != diskGone
	switch {
	case present && s.disk == diskOther:
		return changedFile
	case !s.wanted && present:
		return removeFile
	case !s.wanted:
		return keepFile
	case !present || s.remade || s.disk == diskEdited:
		return makeFile
	case s.differs:
		return retagFile
	}
	return keepFile
}
