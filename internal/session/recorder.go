package session

import "time"

// Recorder accumulates resolved events into an in-memory timeline and, at the
// end of a session, renders them to XML. Sessions are short, so holding the
// timeline in memory and writing once at the end keeps the code simple.
//
// A Recorder is single-consumer: all mutating methods must be called from one
// goroutine. The embedding engine enforces that by funneling every input event
// and manual action through a single worker.
type Recorder struct {
	SessionID string
	Version   string

	// OnAppend, if set, is called with every event as it is appended. The engine
	// uses it to stream a live feed to a UI. It runs on the caller's goroutine.
	OnAppend func(*Event)

	start          time.Time
	scrollInterval time.Duration

	events []*Event
	ds     deltaState

	startedFocus  bool
	lastScroll    time.Duration
	lastScrollSet bool
	lastSelection string // dedup identical consecutive selections
	lastValue     string // dedup identical consecutive value edits
	lastValueAt   time.Duration
	lastValueSet  bool

	// digest accumulators (insertion-ordered)
	apps    []string
	appSeen map[string]bool
	urls    []string
	urlSeen map[string]bool

	focusCount     int
	clickCount     int
	scrollCount    int
	shotCount      int
	noteCount      int
	markCount      int
	selectionCount int
	copyCount      int
	valueCount     int
	dragCount      int
}

// NewRecorder creates a recorder. scrollInterval rate-limits scroll events so a
// fast wheel spin does not flood the timeline.
func NewRecorder(start time.Time, scrollInterval time.Duration, sessionID, version string) *Recorder {
	return &Recorder{
		SessionID:      sessionID,
		Version:        version,
		start:          start,
		scrollInterval: scrollInterval,
		appSeen:        map[string]bool{},
		urlSeen:        map[string]bool{},
	}
}

// add is the single append path, so every event flows through OnAppend.
func (r *Recorder) add(e *Event) {
	r.events = append(r.events, e)
	if r.OnAppend != nil {
		r.OnAppend(e)
	}
}

func (r *Recorder) noteApp(app string) {
	if app == "" || r.appSeen[app] {
		return
	}
	r.appSeen[app] = true
	r.apps = append(r.apps, app)
}

func (r *Recorder) noteURL(url string) {
	if url == "" || r.urlSeen[url] {
		return
	}
	r.urlSeen[url] = true
	r.urls = append(r.urls, url)
}

// focusIfChanged emits a focus keyframe when app/window/URL changed. The very
// first event always emits a session_start focus so every timeline has an anchor.
func (r *Recorder) focusIfChanged(t time.Duration, c Context) {
	chApp, chWin, chURL := r.ds.diff(c)
	first := !r.startedFocus
	if !first && !chApp && !chWin && !chURL {
		return
	}
	trigger := ""
	if first {
		trigger = "session_start"
		r.startedFocus = true
	}
	r.add(&Event{
		T:         t,
		Kind:      KindFocus,
		Trigger:   trigger,
		Ctx:       c,
		NewApp:    first || chApp,
		NewWindow: first || chWin,
		NewURL:    first || chURL,
		Sources:   []string{"ax"},
	})
	r.focusCount++
	r.noteApp(c.App)
	r.noteURL(c.URL)
}

// Focus records an app/focus switch: it emits a keyframe only if the app,
// window, or URL actually changed (the first one anchors the session).
func (r *Recorder) Focus(t time.Duration, c Context) {
	r.focusIfChanged(t, c)
}

// Click records a click and what was under the cursor. ocr / ocrImage are empty
// when OCR is disabled or capture was unavailable.
func (r *Recorder) Click(t time.Duration, c Context, x, y int, ocr, ocrImage string) {
	r.pointerEvent(KindClick, "", t, c, x, y, ocr, ocrImage)
	r.clickCount++
	if ocrImage != "" {
		r.shotCount++
	}
}

// Snapshot records a host-forced capture (the host's snapshot / camera action):
// the same payload as a click, but tagged as a manual snapshot.
func (r *Recorder) Snapshot(t time.Duration, c Context, x, y int, ocr, ocrImage string) {
	r.pointerEvent(KindSnapshot, "manual", t, c, x, y, ocr, ocrImage)
	if ocrImage != "" {
		r.shotCount++
	}
}

func (r *Recorder) pointerEvent(kind, trigger string, t time.Duration, c Context, x, y int, ocr, ocrImage string) {
	r.focusIfChanged(t, c)
	sources := []string{"ax"}
	if ocr != "" || ocrImage != "" {
		sources = append(sources, "ocr")
	}
	r.add(&Event{
		T:        t,
		Kind:     kind,
		Trigger:  trigger,
		Ctx:      c,
		Sources:  sources,
		OCR:      ocr,
		OCRImage: ocrImage,
		X:        x,
		Y:        y,
	})
	r.noteApp(c.App)
	r.noteURL(c.URL)
}

// Scroll records a scroll, rate-limited by scrollInterval. It reports whether an
// event was actually emitted.
func (r *Recorder) Scroll(t time.Duration, c Context, x, y int) bool {
	if r.lastScrollSet && t-r.lastScroll < r.scrollInterval {
		return false
	}
	r.lastScroll = t
	r.lastScrollSet = true

	r.focusIfChanged(t, c)
	r.add(&Event{
		T:     t,
		Kind:  KindScroll,
		Ctx:   c,
		Delta: true,
		X:     x,
		Y:     y,
	})
	r.scrollCount++
	r.noteApp(c.App)
	return true
}

// Selection records highlighted text. Identical consecutive selections are
// deduped (the AX observer and the mouse-up probe can both report the same one).
func (r *Recorder) Selection(t time.Duration, c Context, text string) {
	if text == "" || text == r.lastSelection {
		return
	}
	r.lastSelection = text
	r.focusIfChanged(t, c)
	r.add(&Event{T: t, Kind: KindSelection, Ctx: c, Payload: text, Sources: []string{"ax"}})
	r.selectionCount++
	r.noteApp(c.App)
	r.noteURL(c.URL)
}

// Copy records a ⌘C / ⌘X and the copied text.
func (r *Recorder) Copy(t time.Duration, c Context, text string) {
	if text == "" {
		return
	}
	r.focusIfChanged(t, c)
	r.add(&Event{T: t, Kind: KindCopy, Ctx: c, Payload: text, Sources: []string{"ax"}})
	r.copyCount++
	r.noteApp(c.App)
	r.noteURL(c.URL)
}

// Value records a focused-field value change. Identical values, and bursts
// within scrollInterval, are suppressed so typing doesn't flood the timeline.
func (r *Recorder) Value(t time.Duration, c Context, text string) {
	if text == "" || text == r.lastValue {
		return
	}
	if r.lastValueSet && t-r.lastValueAt < r.scrollInterval {
		r.lastValue = text // remember the latest, but don't emit yet
		return
	}
	r.lastValue = text
	r.lastValueAt = t
	r.lastValueSet = true
	r.focusIfChanged(t, c)
	r.add(&Event{T: t, Kind: KindValue, Ctx: c, Payload: text, Sources: []string{"ax"}})
	r.valueCount++
	r.noteApp(c.App)
	r.noteURL(c.URL)
}

// Drag records a mouse drag that ended without selecting text.
func (r *Recorder) Drag(t time.Duration, c Context, fromX, fromY, toX, toY int) {
	r.focusIfChanged(t, c)
	r.add(&Event{T: t, Kind: KindDrag, Ctx: c,
		FromX: fromX, FromY: fromY, X: toX, Y: toY, Sources: []string{"ax"}})
	r.dragCount++
	r.noteApp(c.App)
	r.noteURL(c.URL)
}

// Note inserts a manual free-text note at time t (the host's "insert note").
func (r *Recorder) Note(t time.Duration, text string) {
	if text == "" {
		return
	}
	r.add(&Event{T: t, Kind: KindNote, Note: text})
	r.noteCount++
}

// Mark inserts a manual bookmark at time t.
func (r *Recorder) Mark(t time.Duration, label string) {
	r.add(&Event{T: t, Kind: KindMark, Label: label})
	r.markCount++
}

// Elapsed returns how long the session has been running, for stamping manual
// events that don't originate from an input event.
func (r *Recorder) Elapsed(now time.Time) time.Duration { return now.Sub(r.start) }

// Summary is the end-of-session report.
type Summary struct {
	Duration   time.Duration
	Events     int // input events (clicks + scrolls + selections + copies + drags)
	Focus      int
	Clicks     int
	Scrolls    int
	Selections int
	Copies     int
	Values     int
	Drags      int
	Shots      int
	Notes      int
	Marks      int
	Apps       []string
	URLs       []string
}

// Summary computes the run's metrics.
func (r *Recorder) Summary() Summary {
	var dur time.Duration
	if n := len(r.events); n > 0 {
		dur = r.events[n-1].T
	}
	return Summary{
		Duration:   dur,
		Events:     r.clickCount + r.scrollCount + r.selectionCount + r.copyCount + r.dragCount,
		Focus:      r.focusCount,
		Clicks:     r.clickCount,
		Scrolls:    r.scrollCount,
		Selections: r.selectionCount,
		Copies:     r.copyCount,
		Values:     r.valueCount,
		Drags:      r.dragCount,
		Shots:      r.shotCount,
		Notes:      r.noteCount,
		Marks:      r.markCount,
		Apps:       r.apps,
		URLs:       r.urls,
	}
}
