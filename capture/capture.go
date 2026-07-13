// Package capture is the embeddable gostcontext engine. It is the single public
// entry point a host application (CLI, GUI, service) drives: install the input
// tap once, then Start / Stop recording sessions and, while a session runs,
// inject manual actions (Note, Snapshot, Mark) at the current timepoint.
//
// It is designed as a reference for embedding the engine behind a UI: everything
// a host needs is here, and nothing else in the module has to be imported.
//
// Threading: the macOS input tap must live on the process's main run loop.
//   - A CLI installs the tap, then blocks the main thread in HostRunLoop.
//   - A GUI installs the tap and lets its own framework run the main loop.
//
// All recorder state is owned by a single worker goroutine, so callers may drive
// the engine from any goroutine (e.g. HTTP handlers) safely.
package capture

import (
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/a-finance-bro/gostcontext/internal/config"
	"github.com/a-finance-bro/gostcontext/internal/macos"
	"github.com/a-finance-bro/gostcontext/internal/session"
)

// Version is stamped into every session.xml.
const Version = "0.1.0"

// Tuning for the worker's derived events.
const (
	scrollSettle  = 250 * time.Millisecond // quiet gap that ends a scroll gesture
	dragThreshold = 8.0                    // px a mouse-up must travel to count as a drag
)

// Source is the native input the engine consumes. macos.RealSource is the
// production implementation; tests inject a fake so the engine's concurrency and
// event logic run without cgo or a live desktop.
type Source interface {
	InstallTap() error
	Events() <-chan macos.RawEvent
	Drain()
	ContextAt(x, y float64) macos.Context
	FrontmostContext() macos.Context
	SelectedText() string
	Clipboard() string
	CursorPos() (float64, float64)
	OCRAt(x, y, w, h float64, pngPath string) string
}

// Event is a live view of one timeline entry, delivered to Options.OnEvent as it
// is recorded. Its JSON tags make it directly streamable to a UI.
type Event struct {
	T       string `json:"t"`
	Kind    string `json:"kind"`
	App     string `json:"app,omitempty"`
	Window  string `json:"window,omitempty"`
	URL     string `json:"url,omitempty"`
	Role    string `json:"role,omitempty"`
	Text    string `json:"text,omitempty"`
	OCR     string `json:"ocr,omitempty"`
	Payload string `json:"payload,omitempty"` // selection / copy / value text
	Note    string `json:"note,omitempty"`
	Label   string `json:"label,omitempty"`
	X       int    `json:"x,omitempty"`
	Y       int    `json:"y,omitempty"`
}

// Options configures an Engine.
type Options struct {
	OutputDir       string
	OCR             bool
	AlwaysOCR       bool // OCR on every click; default false = only when AX finds no text
	KeepScreenshots bool
	RegionW         float64
	RegionH         float64
	ScrollInterval  time.Duration

	// Per-kind capture toggles. Zero value = capture everything; set a flag to
	// suppress that kind (focus keyframes always record — they anchor context).
	NoClicks     bool
	NoScrolls    bool
	NoSelections bool
	NoCopies     bool
	NoValues     bool
	NoDrags      bool

	// OnEvent, if set, is called for every recorded event (input and manual) as
	// it happens. It runs on the engine's worker goroutine, so keep it quick and
	// make any fan-out (e.g. an SSE hub) goroutine-safe.
	OnEvent func(Event)

	// DebugLog, if set, receives a line for every raw native event received and
	// every event actually recorded, so a dropped trigger can be traced. All
	// writes come from the single worker goroutine.
	DebugLog io.Writer
}

// DefaultOptions returns the balanced defaults shared with the CLI.
func DefaultOptions() Options {
	c := config.Default()
	return Options{
		OutputDir: c.OutputDir, OCR: c.OCREnabled, KeepScreenshots: c.KeepScreens,
		RegionW: c.RegionW, RegionH: c.RegionH, ScrollInterval: c.ScrollInterval,
	}
}

// Result is returned by Stop.
type Result struct {
	Dir         string
	XMLPath     string
	Duration    time.Duration
	Focus       int
	Clicks      int
	Scrolls     int
	Selections  int
	Copies      int
	Values      int
	Drags       int
	Screenshots int
	Notes       int
	Marks       int
	Apps        []string
	URLs        []string
}

// Counts is a live snapshot of the running session for a status HUD.
type Counts struct {
	Running    bool `json:"running"`
	Focus      int  `json:"focus"`
	Clicks     int  `json:"clicks"`
	Scrolls    int  `json:"scrolls"`
	Selections int  `json:"selections"`
	Copies     int  `json:"copies"`
	Values     int  `json:"values"`
	Drags      int  `json:"drags"`
	Snapshots  int  `json:"snapshots"`
	Notes      int  `json:"notes"`
	Marks      int  `json:"marks"`
}

type cmdKind int

const (
	cmdNote cmdKind = iota
	cmdMark
	cmdSnapshot
)

type command struct {
	kind cmdKind
	text string
}

// Engine is the capture engine. Create one with New.
type Engine struct {
	opts Options
	src  Source

	mu         sync.Mutex
	running    bool
	rec        *session.Recorder
	dir        string
	startedISO string
	cnt        Counts
	lastResult Result

	cmds   chan command
	stopWk chan struct{}
	doneWk chan struct{}
}

// New creates an engine backed by the real native input source. Call InstallTap
// once before the first Start.
func New(opts Options) *Engine { return &Engine{opts: opts, src: macos.RealSource()} }

// newWithSource creates an engine over a custom source, for tests.
func newWithSource(opts Options, src Source) *Engine {
	return &Engine{opts: opts, src: src}
}

// Options returns a copy of the current tunable options (for a settings UI).
func (e *Engine) Options() Options {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.opts
}

// SetOptions updates the tunable capture settings, ignored while a session is
// running. OutputDir and OnEvent are preserved (they are wiring, not settings).
func (e *Engine) SetOptions(o Options) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.running {
		return
	}
	o.OutputDir = e.opts.OutputDir
	o.OnEvent = e.opts.OnEvent
	o.DebugLog = e.opts.DebugLog
	e.opts = o
}

// LockMainThread pins the calling goroutine to the main OS thread. Call it from
// an init() in package main so InstallTap and HostRunLoop share one run loop.
func LockMainThread() { macos.LockMainThread() }

// InstallTap installs the input tap on the main run loop. Idempotent; call once
// from the locked main thread. Returns an error if Accessibility permission is
// missing.
func (e *Engine) InstallTap() error { return e.src.InstallTap() }

// HostRunLoop runs the macOS main run loop until StopHostLoop. Standalone hosts
// (a CLI) call this on the main thread; a GUI host does not (its framework runs
// the loop and services the tap).
func (e *Engine) HostRunLoop() { macos.HostRunLoop() }

// StopHostLoop unblocks HostRunLoop.
func (e *Engine) StopHostLoop() { macos.StopHostLoop() }

// Running reports whether a session is active.
func (e *Engine) Running() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running
}

// Status returns a live snapshot of the current session.
func (e *Engine) Status() Counts {
	e.mu.Lock()
	defer e.mu.Unlock()
	c := e.cnt
	c.Running = e.running
	return c
}

// Start begins a new recording session and returns its folder. If one is already
// running it is a no-op that returns the current folder.
func (e *Engine) Start() (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.running {
		return e.dir, nil
	}

	now := time.Now()
	id := "session-" + now.Format("20060102-150405")
	dir := filepath.Join(e.opts.OutputDir, id)
	if err := os.MkdirAll(filepath.Join(dir, "screenshots"), 0o755); err != nil {
		return "", err
	}

	rec := session.NewRecorder(now, e.opts.ScrollInterval, id, Version)
	rec.OnAppend = e.onAppend

	e.rec = rec
	e.dir = dir
	e.startedISO = now.Format(time.RFC3339)
	e.cnt = Counts{}
	e.cmds = make(chan command, 64)
	e.stopWk = make(chan struct{})
	e.doneWk = make(chan struct{})
	e.running = true

	e.src.Drain() // discard events tapped between sessions
	// Snapshot options for the session so the worker never reads shared state.
	go e.worker(rec, dir, now, e.opts, e.cmds, e.stopWk, e.doneWk)
	return dir, nil
}

// Stop ends the session, writes session.xml, and returns the result. Safe from
// any goroutine; a no-op (returning the last result) if nothing is running.
func (e *Engine) Stop() (Result, error) {
	e.mu.Lock()
	if !e.running {
		res := e.lastResult
		e.mu.Unlock()
		return res, nil
	}
	e.running = false
	rec, dir, iso := e.rec, e.dir, e.startedISO
	stop, done := e.stopWk, e.doneWk
	e.mu.Unlock()

	close(stop) // ask the worker to drain and exit
	<-done      // no more recorder mutations after this

	xmlPath := filepath.Join(dir, "session.xml")
	f, err := os.Create(xmlPath)
	if err != nil {
		return Result{}, err
	}
	if err := rec.WriteXML(f, iso); err != nil {
		f.Close()
		return Result{}, err
	}
	f.Close()

	s := rec.Summary()
	res := Result{
		Dir: dir, XMLPath: xmlPath, Duration: s.Duration,
		Focus: s.Focus, Clicks: s.Clicks, Scrolls: s.Scrolls,
		Selections: s.Selections, Copies: s.Copies, Values: s.Values, Drags: s.Drags,
		Screenshots: s.Shots, Notes: s.Notes, Marks: s.Marks,
		Apps: s.Apps, URLs: s.URLs,
	}
	e.mu.Lock()
	e.lastResult = res
	e.rec = nil
	e.mu.Unlock()
	return res, nil
}

// Note inserts a free-text note at the current timepoint (the host's
// "insert note" action).
func (e *Engine) Note(text string) { e.enqueue(command{cmdNote, text}) }

// Mark inserts a bookmark at the current timepoint.
func (e *Engine) Mark(label string) { e.enqueue(command{cmdMark, label}) }

// Snapshot forces a screenshot + OCR of the cursor region now (the host's
// snapshot / camera action).
func (e *Engine) Snapshot() { e.enqueue(command{cmdSnapshot, ""}) }

func (e *Engine) enqueue(c command) {
	e.mu.Lock()
	cmds, running := e.cmds, e.running
	e.mu.Unlock()
	if !running || cmds == nil {
		return
	}
	select {
	case cmds <- c:
	default: // never block the caller
	}
}

// onAppend runs on the worker goroutine for every recorded event: it updates the
// live counters and forwards a view to the host's OnEvent callback.
func (e *Engine) onAppend(ev *session.Event) {
	e.mu.Lock()
	switch ev.Kind {
	case session.KindFocus:
		e.cnt.Focus++
	case session.KindClick:
		e.cnt.Clicks++
	case session.KindScroll:
		e.cnt.Scrolls++
	case session.KindSelection:
		e.cnt.Selections++
	case session.KindCopy:
		e.cnt.Copies++
	case session.KindValue:
		e.cnt.Values++
	case session.KindDrag:
		e.cnt.Drags++
	case session.KindSnapshot:
		e.cnt.Snapshots++
	case session.KindNote:
		e.cnt.Notes++
	case session.KindMark:
		e.cnt.Marks++
	}
	cb := e.opts.OnEvent
	dbg := e.opts.DebugLog
	e.mu.Unlock()
	if dbg != nil {
		fmt.Fprintf(dbg, "%s  REC  %-9s %s\n", fmtTime(ev.T), ev.Kind, recDetail(ev))
	}
	if cb != nil {
		cb(toView(ev))
	}
}

// rawName maps a raw native event kind to a label for the debug log.
func rawName(kind int) string {
	switch kind {
	case macos.KindClick:
		return "click"
	case macos.KindScroll:
		return "scroll"
	case macos.KindMouseUp:
		return "mouseup"
	case macos.KindCopy:
		return "copy"
	case macos.KindSelection:
		return "selection"
	case macos.KindValue:
		return "value"
	case macos.KindNav:
		return "nav"
	case macos.KindFocus:
		return "focus"
	}
	return "?"
}

// dq quotes and truncates a payload string for one-line debug output.
func dq(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\n", "⏎")
	if len(s) > 80 {
		s = s[:80] + "…"
	}
	return "\"" + s + "\""
}

func recDetail(ev *session.Event) string {
	var b strings.Builder
	add := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&b, "%s=%s ", k, dq(v))
		}
	}
	add("app", ev.Ctx.App)
	add("win", ev.Ctx.Window)
	add("url", ev.Ctx.URL)
	add("role", ev.Ctx.Role)
	add("text", ev.Ctx.Text)
	add("ocr", ev.OCR)
	add("payload", ev.Payload)
	add("note", ev.Note)
	add("label", ev.Label)
	return strings.TrimSpace(b.String())
}

func (e *Engine) worker(rec *session.Recorder, dir string, start time.Time,
	opts Options, cmds <-chan command, stop, done chan struct{}) {
	defer close(done)
	events := e.src.Events()

	// Drag detection needs the last mouse-down; scroll-end needs a debounce.
	var downX, downY float64
	var haveDown bool
	var pendingScroll *macos.RawEvent
	scrollTimer := time.NewTimer(time.Hour)
	scrollTimer.Stop()

	flushScroll := func() {
		if pendingScroll == nil {
			return
		}
		ev := *pendingScroll
		pendingScroll = nil
		t := ev.T.Sub(start)
		c := toSessionCtx(e.src.ContextAt(ev.X, ev.Y))
		rec.Scroll(t, c, int(ev.X), int(ev.Y))
	}

	handle := func(ev macos.RawEvent) {
		t := ev.T.Sub(start)
		if opts.DebugLog != nil {
			fmt.Fprintf(opts.DebugLog, "%s  RAW  %-9s x=%.0f y=%.0f %s\n",
				fmtTime(t), rawName(ev.Kind), ev.X, ev.Y, dq(ev.Text))
		}
		switch ev.Kind {
		case macos.KindClick:
			downX, downY, haveDown = ev.X, ev.Y, true
			if opts.NoClicks {
				return
			}
			c := toSessionCtx(e.src.ContextAt(ev.X, ev.Y))
			ocr, rel := e.maybeOCR(opts, dir, t, ev.X, ev.Y, "click", c.Text)
			rec.Click(t, c, int(ev.X), int(ev.Y), ocr, rel)

		case macos.KindScroll:
			if opts.NoScrolls {
				return
			}
			s := ev // coalesce: keep only the latest tick until scrolling settles
			pendingScroll = &s
			scrollTimer.Reset(scrollSettle)

		case macos.KindMouseUp:
			// A release is either the end of a selection or a drag (or a plain
			// click, already recorded on mouse-down — nothing more to do).
			if sel := e.src.SelectedText(); sel != "" {
				if !opts.NoSelections {
					rec.Selection(t, toSessionCtx(e.src.ContextAt(ev.X, ev.Y)), sel)
				}
			} else if !opts.NoDrags && haveDown && math.Hypot(ev.X-downX, ev.Y-downY) > dragThreshold {
				rec.Drag(t, toSessionCtx(e.src.ContextAt(ev.X, ev.Y)),
					int(downX), int(downY), int(ev.X), int(ev.Y))
			}
			haveDown = false

		case macos.KindCopy:
			if !opts.NoCopies {
				rec.Copy(t, toSessionCtx(e.src.FrontmostContext()), e.src.Clipboard())
			}

		case macos.KindSelection:
			if !opts.NoSelections {
				rec.Selection(t, toSessionCtx(e.src.FrontmostContext()), ev.Text)
			}

		case macos.KindValue:
			if !opts.NoValues {
				rec.Value(t, toSessionCtx(e.src.FrontmostContext()), ev.Text)
			}

		case macos.KindFocus, macos.KindNav:
			// App switch or in-app window/tab/title change: resolve the frontmost.
			rec.Focus(t, toSessionCtx(e.src.FrontmostContext()))
		}
	}

	for {
		select {
		case ev := <-events:
			handle(ev)
		case <-scrollTimer.C:
			flushScroll()
		case c := <-cmds:
			e.processCmd(rec, dir, start, opts, c)
		case <-stop:
			for { // drain buffered input AND commands, flush the last scroll, exit
				select {
				case ev := <-events:
					handle(ev)
				case c := <-cmds:
					e.processCmd(rec, dir, start, opts, c)
				default:
					flushScroll()
					return
				}
			}
		}
	}
}

func (e *Engine) processCmd(rec *session.Recorder, dir string, start time.Time, opts Options, c command) {
	t := time.Since(start)
	switch c.kind {
	case cmdNote:
		rec.Note(t, c.text)
	case cmdMark:
		rec.Mark(t, c.text)
	case cmdSnapshot:
		x, y := e.src.CursorPos()
		ctx := toSessionCtx(e.src.ContextAt(x, y))
		ocr, rel := e.captureOCR(opts, dir, t, x, y, "snap") // manual snapshot always OCRs
		rec.Snapshot(t, ctx, int(x), int(y), ocr, rel)
	}
}

// maybeOCR gates the (expensive) Vision pass: by default it runs only when the
// Accessibility layer found no text under the cursor, so the common case where AX
// already resolved the element stays instant. AlwaysOCR forces it.
func (e *Engine) maybeOCR(opts Options, dir string, t time.Duration, x, y float64, prefix, axText string) (ocr, rel string) {
	if !opts.OCR {
		return "", ""
	}
	if !opts.AlwaysOCR && axText != "" {
		return "", ""
	}
	return e.captureOCR(opts, dir, t, x, y, prefix)
}

// captureOCR runs the Vision OCR pass and, if screenshots are kept, saves the
// PNG. It returns the OCR text and the session-relative image path (empty when
// disabled or when capture was unavailable).
func (e *Engine) captureOCR(opts Options, dir string, t time.Duration, x, y float64, prefix string) (ocr, rel string) {
	if !opts.OCR {
		return "", ""
	}
	var save string
	if opts.KeepScreenshots {
		rel = filepath.Join("screenshots", fmt.Sprintf("%s-%s.png", prefix, fileStamp(t)))
		save = filepath.Join(dir, rel)
	}
	ocr = e.src.OCRAt(x, y, opts.RegionW, opts.RegionH, save)
	if ocr == "" && rel != "" {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			rel = "" // capture failed; don't advertise a file that isn't there
		}
	}
	return
}

func toSessionCtx(c macos.Context) session.Context {
	return session.Context{
		App: c.App, Bundle: c.Bundle, Window: c.Window,
		URL: c.URL, Role: c.Role, Text: c.Text,
	}
}

func toView(ev *session.Event) Event {
	return Event{
		T: fmtTime(ev.T), Kind: ev.Kind,
		App: ev.Ctx.App, Window: ev.Ctx.Window, URL: ev.Ctx.URL,
		Role: ev.Ctx.Role, Text: ev.Ctx.Text, OCR: ev.OCR,
		Payload: ev.Payload, Note: ev.Note, Label: ev.Label, X: ev.X, Y: ev.Y,
	}
}

func fmtTime(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	ms := d.Milliseconds()
	return fmt.Sprintf("%02d:%02d.%03d", ms/60000, (ms%60000)/1000, ms%1000)
}

func fileStamp(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	ms := d.Milliseconds()
	return fmt.Sprintf("%02d_%02d_%03d", ms/60000, (ms%60000)/1000, ms%1000)
}
