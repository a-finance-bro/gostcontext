// Package session turns a stream of resolved input events into a compact,
// delta-compressed, agent-readable XML timeline. It has no macOS dependencies
// so the whole thing is ordinary, testable Go.
package session

import "time"

// Context is what was resolved under the cursor for a single event.
type Context struct {
	App    string
	Bundle string
	Window string
	URL    string
	Role   string // AX role of the element directly under the cursor
	Text   string // best text of that element (value / title / description)
}

// Event kinds.
const (
	KindFocus     = "focus"     // app / window / URL changed (a keyframe)
	KindClick     = "click"     // a click, carrying what was pointed at
	KindScroll    = "scroll"    // a scroll (coalesced to its settled end)
	KindSelection = "selection" // text was highlighted
	KindCopy      = "copy"      // ⌘C / ⌘X — the copied text
	KindValue     = "value"     // the focused field's value changed
	KindDrag      = "drag"      // a mouse drag from one point to another
	KindNote      = "note"      // a manual free-text note inserted by the host
	KindMark      = "mark"      // a manual bookmark inserted by the host
	KindSnapshot  = "snapshot"  // a manual screenshot + OCR forced by the host
)

// Event is one entry in the timeline.
type Event struct {
	T       time.Duration
	Kind    string
	Trigger string // e.g. "session_start"; empty otherwise
	Ctx     Context

	// Which keyframe fields this event actually introduces. Focus events only
	// render the fields that changed, which is the delta compression.
	NewApp    bool
	NewWindow bool
	NewURL    bool

	// Click / snapshot payload.
	Sources  []string // e.g. ["ax", "ocr"]
	OCR      string
	OCRImage string
	X, Y     int

	// Scroll payload.
	Delta bool

	// Text payload for selection / copy / value.
	Payload string

	// Drag payload: from (FromX,FromY) to (X,Y).
	FromX, FromY int

	// Manual-annotation payload.
	Note  string // note text (KindNote)
	Label string // bookmark label (KindMark)
}
