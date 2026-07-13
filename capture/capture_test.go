package capture

import (
	"encoding/xml"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a-finance-bro/gostcontext/internal/macos"
)

// fakeSource is an in-memory input source: it lets the engine's concurrency and
// event logic run under `go test -race` with no cgo and no live desktop.
type fakeSource struct {
	ch       chan macos.RawEvent
	ctx      macos.Context
	front    macos.Context
	selText  string
	clip     string
	ocrCalls int32
}

func newFake() *fakeSource {
	return &fakeSource{
		ch:    make(chan macos.RawEvent, 128),
		ctx:   macos.Context{App: "Chrome", Bundle: "com.google.Chrome", Window: "W", Role: "AXButton", Text: "Go"},
		front: macos.Context{App: "Chrome", Bundle: "com.google.Chrome", Window: "W"},
	}
}

func (f *fakeSource) InstallTap() error                    { return nil }
func (f *fakeSource) Events() <-chan macos.RawEvent        { return f.ch }
func (f *fakeSource) Drain()                               {}
func (f *fakeSource) ContextAt(x, y float64) macos.Context { return f.ctx }
func (f *fakeSource) FrontmostContext() macos.Context      { return f.front }
func (f *fakeSource) SelectedText() string                 { return f.selText }
func (f *fakeSource) Clipboard() string                    { return f.clip }
func (f *fakeSource) CursorPos() (float64, float64)        { return 100, 100 }
func (f *fakeSource) OCRAt(x, y, w, h float64, p string) string {
	atomic.AddInt32(&f.ocrCalls, 1)
	return ""
}
func (f *fakeSource) emit(kind int, x, y float64, text string) {
	f.ch <- macos.RawEvent{Kind: kind, X: x, Y: y, Text: text, T: time.Now()}
}

func opts(dir string) Options {
	return Options{OutputDir: dir, OCR: false, ScrollInterval: 10 * time.Millisecond}
}

func TestEngineCapturesAllKinds(t *testing.T) {
	f := newFake()
	var mu sync.Mutex
	var live []Event
	o := opts(t.TempDir())
	o.OnEvent = func(ev Event) { mu.Lock(); live = append(live, ev); mu.Unlock() }
	eng := newWithSource(o, f)

	if _, err := eng.Start(); err != nil {
		t.Fatal(err)
	}
	f.clip = "copied text"
	f.emit(macos.KindClick, 10, 10, "")
	f.emit(macos.KindScroll, 10, 20, "")
	f.emit(macos.KindSelection, 0, 0, "highlighted phrase")
	f.emit(macos.KindCopy, 0, 0, "")
	f.emit(macos.KindValue, 0, 0, "typed value")
	eng.Note("a note")
	eng.Mark("a mark")
	eng.Snapshot()

	res, err := eng.Stop() // Stop drains all buffered events before finalizing
	if err != nil {
		t.Fatal(err)
	}

	c := eng.Status()
	if c.Clicks != 1 || c.Scrolls != 1 || c.Selections != 1 || c.Copies != 1 ||
		c.Values != 1 || c.Notes != 1 || c.Marks != 1 || c.Snapshots != 1 {
		t.Fatalf("counts off: %+v", c)
	}

	xmlBytes, err := os.ReadFile(res.XMLPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := xml.Unmarshal(xmlBytes, new(struct {
		XMLName xml.Name
	})); err != nil {
		t.Fatalf("session.xml not well-formed: %v", err)
	}
	body := string(xmlBytes)
	for _, needle := range []string{
		"<selection>highlighted phrase</selection>",
		"<copy>copied text</copy>",
		"<value>typed value</value>",
		"<note>a note</note>",
		`kind="snapshot"`,
	} {
		if !strings.Contains(body, needle) {
			t.Fatalf("session.xml missing %q", needle)
		}
	}

	mu.Lock()
	got := len(live)
	mu.Unlock()
	if got == 0 {
		t.Fatal("OnEvent never fired")
	}
}

func TestMouseUpSelectionAndDrag(t *testing.T) {
	// A release with a selection → selection event.
	f := newFake()
	f.selText = "picked"
	eng := newWithSource(opts(t.TempDir()), f)
	eng.Start()
	f.emit(macos.KindClick, 5, 5, "")
	f.emit(macos.KindMouseUp, 6, 6, "")
	eng.Stop()
	if c := eng.Status(); c.Selections != 1 || c.Drags != 0 {
		t.Fatalf("mouse-up selection: %+v", c)
	}

	// A release far from the press with no selection → drag event.
	f2 := newFake()
	f2.selText = ""
	eng2 := newWithSource(opts(t.TempDir()), f2)
	eng2.Start()
	f2.emit(macos.KindClick, 10, 10, "")
	f2.emit(macos.KindMouseUp, 300, 300, "")
	eng2.Stop()
	if c := eng2.Status(); c.Drags != 1 || c.Selections != 0 {
		t.Fatalf("mouse-up drag: %+v", c)
	}
}

func TestCaptureToggles(t *testing.T) {
	f := newFake()
	o := opts(t.TempDir())
	o.NoScrolls = true
	o.NoSelections = true
	eng := newWithSource(o, f)
	eng.Start()
	f.emit(macos.KindClick, 1, 1, "")
	f.emit(macos.KindScroll, 1, 2, "")             // suppressed
	f.emit(macos.KindSelection, 0, 0, "highlight") // suppressed
	f.emit(macos.KindValue, 0, 0, "kept")          // still on
	eng.Stop()

	c := eng.Status()
	if c.Scrolls != 0 || c.Selections != 0 {
		t.Fatalf("toggled-off kinds still recorded: %+v", c)
	}
	if c.Clicks != 1 || c.Values != 1 {
		t.Fatalf("toggled-on kinds missing: %+v", c)
	}
}

func TestOCRGate(t *testing.T) {
	// AX already has text → the expensive OCR is skipped.
	f := newFake()
	f.ctx.Text = "resolved by AX"
	o := opts(t.TempDir())
	o.OCR = true
	eng := newWithSource(o, f)
	eng.Start()
	f.emit(macos.KindClick, 1, 1, "")
	eng.Stop()
	if n := atomic.LoadInt32(&f.ocrCalls); n != 0 {
		t.Fatalf("OCR should be skipped when AX has text, got %d calls", n)
	}

	// AX empty → OCR fills the gap.
	f2 := newFake()
	f2.ctx.Text = ""
	o2 := opts(t.TempDir())
	o2.OCR = true
	eng2 := newWithSource(o2, f2)
	eng2.Start()
	f2.emit(macos.KindClick, 1, 1, "")
	eng2.Stop()
	if n := atomic.LoadInt32(&f2.ocrCalls); n != 1 {
		t.Fatalf("OCR should run when AX is empty, got %d calls", n)
	}

	// AlwaysOCR forces it even when AX has text.
	f3 := newFake()
	f3.ctx.Text = "resolved by AX"
	o3 := opts(t.TempDir())
	o3.OCR, o3.AlwaysOCR = true, true
	eng3 := newWithSource(o3, f3)
	eng3.Start()
	f3.emit(macos.KindClick, 1, 1, "")
	eng3.Stop()
	if n := atomic.LoadInt32(&f3.ocrCalls); n != 1 {
		t.Fatalf("AlwaysOCR should force OCR, got %d calls", n)
	}
}
