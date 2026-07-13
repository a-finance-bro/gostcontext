// Package macos is the cgo bridge to the native macOS frameworks that power
// gostcontext: a Quartz event tap (CoreGraphics) for clicks and scrolls, the
// Accessibility API (AXUIElement) for resolving what sits under the cursor, and
// Apple Vision for on-device OCR of the pixels around it.
//
// Everything runs in-process; there is no Python, no sidecar, and no runtime to
// install. The heavy lifting lives in bridge.m and is reached purely through
// cgo.
package macos

/*
#cgo CFLAGS: -x objective-c -fobjc-arc -Wno-deprecated-declarations
#cgo LDFLAGS: -framework Cocoa -framework CoreGraphics -framework ApplicationServices -framework ScreenCaptureKit -framework CoreMedia -framework Vision -framework ImageIO
#include <stdlib.h>
#include "bridge.h"
*/
import "C"

import (
	"encoding/json"
	"errors"
	"runtime"
	"time"
	"unsafe"
)

// RawEvent is a single low-level input event delivered from the native layer.
type RawEvent struct {
	Kind int
	X, Y float64
	T    time.Time
	Text string // payload for selection / copy / value events
}

// Kind values. The tap emits click/scroll/mouse-up; NSWorkspace emits focus; the
// keyboard chord emits copy; the per-app AX observer emits selection/value/nav.
const (
	KindClick     = 1
	KindScroll    = 2
	KindFocus     = 3 // app switch (no coordinates)
	KindMouseUp   = 4 // raw mouse-up → the worker probes for a selection / drag
	KindCopy      = 5 // ⌘C / ⌘X
	KindSelection = 6 // text selection changed
	KindValue     = 7 // focused field's value changed
	KindNav       = 8 // window / tab / title change → re-resolve the frontmost app
)

// A small buffer so a burst of scroll events never blocks the tap callback.
var eventCh = make(chan RawEvent, 256)

// Events returns the channel of raw input events produced by the tap.
func Events() <-chan RawEvent { return eventCh }

func push(ev RawEvent) {
	// Non-blocking: if the consumer is behind, drop rather than stall the native
	// callback (a slow tap callback gets disabled by the OS).
	select {
	case eventCh <- ev:
	default:
	}
}

//export gostOnEvent
func gostOnEvent(kind C.int, x C.double, y C.double) {
	var k int
	switch int(kind) {
	case 1:
		k = KindClick
	case 2:
		k = KindScroll
	case 3:
		k = KindMouseUp
	default:
		return
	}
	push(RawEvent{Kind: k, X: float64(x), Y: float64(y), T: time.Now()})
}

//export gostOnFocus
func gostOnFocus() { push(RawEvent{Kind: KindFocus, T: time.Now()}) }

//export gostOnCopy
func gostOnCopy() { push(RawEvent{Kind: KindCopy, T: time.Now()}) }

//export gostOnAXNotification
func gostOnAXNotification(notif *C.char, text *C.char) {
	n := C.GoString(notif)
	ev := RawEvent{T: time.Now(), Text: C.GoString(text)}
	switch n {
	case "AXSelectedTextChanged":
		ev.Kind = KindSelection
	case "AXValueChanged":
		ev.Kind = KindValue
	default: // AXFocusedWindowChanged, AXMainWindowChanged, AXTitleChanged, …
		ev.Kind = KindNav
	}
	push(ev)
}

// LockMainThread pins the calling goroutine to its OS thread. A host must call
// this (via an init) so that InstallTap and HostRunLoop share the process's main
// run loop.
func LockMainThread() { runtime.LockOSThread() }

// InstallTap installs the event tap on the current run loop. It is idempotent
// and must be called from the locked main OS thread that later runs the loop.
// The tap stays installed for the process lifetime; recording is gated by the
// consumer draining Events, so a host can install once and record many sessions.
func InstallTap() error {
	if C.gostStartEventTap() != 0 {
		return errors.New("could not create event tap")
	}
	return nil
}

// HostRunLoop runs the main thread's CFRunLoop until StopHostLoop is called. It
// blocks. A GUI host that already runs the main run loop does not call this; the
// tap it installed is serviced by the host's own loop.
func HostRunLoop() { C.gostRunLoop() }

// StopHostLoop unblocks HostRunLoop.
func StopHostLoop() { C.gostStopRunLoop() }

// Drain discards any buffered input events. Call it when a session starts so
// stale events tapped between sessions are not attributed to the new one.
func Drain() {
	for {
		select {
		case <-eventCh:
		default:
			return
		}
	}
}

// Context is what the Accessibility API resolved under the cursor.
type Context struct {
	App    string `json:"app"`
	Bundle string `json:"bundle"`
	Window string `json:"window"`
	URL    string `json:"url"`
	Role   string `json:"role"`
	Text   string `json:"text"`
}

// CursorPos returns the current mouse location in global, top-left-origin points
// — the same coordinate space as the tap and the Accessibility API.
func CursorPos() (float64, float64) {
	var x, y C.double
	C.gostCursorPos(&x, &y)
	return float64(x), float64(y)
}

// ContextAt resolves the UI element at the given global screen coordinates.
func ContextAt(x, y float64) Context {
	cs := C.gostContextAt(C.double(x), C.double(y))
	if cs == nil {
		return Context{}
	}
	defer C.free(unsafe.Pointer(cs))
	var ctx Context
	_ = json.Unmarshal([]byte(C.GoString(cs)), &ctx)
	return ctx
}

// FrontmostContext resolves the frontmost app and its focused window, cursor-
// independent. Used to give an app/focus switch its context.
func FrontmostContext() Context {
	cs := C.gostFrontmostContext()
	if cs == nil {
		return Context{}
	}
	defer C.free(unsafe.Pointer(cs))
	var ctx Context
	_ = json.Unmarshal([]byte(C.GoString(cs)), &ctx)
	return ctx
}

// OCRAt captures a w×h region centered on (x,y), OCRs it with Apple Vision, and
// returns the recognized text. If pngPath is non-empty the region is saved there.
func OCRAt(x, y, w, h float64, pngPath string) string {
	var cp *C.char
	if pngPath != "" {
		cp = C.CString(pngPath)
		defer C.free(unsafe.Pointer(cp))
	}
	cs := C.gostOCRAt(C.double(x), C.double(y), C.double(w), C.double(h), cp)
	if cs == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(cs))
	return C.GoString(cs)
}

func cstr(cs *C.char) string {
	if cs == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(cs))
	return C.GoString(cs)
}

// SelectedText returns the current selection of the focused UI element.
func SelectedText() string { return cstr(C.gostSelectedText()) }

// Clipboard returns the general pasteboard's string contents.
func Clipboard() string { return cstr(C.gostClipboard()) }

// Source is the real, native input source. It satisfies the interface the
// capture engine depends on, which lets the engine be unit-tested against a fake.
type Source struct{}

// RealSource returns the native macOS input source.
func RealSource() *Source { return &Source{} }

func (*Source) InstallTap() error              { return InstallTap() }
func (*Source) Events() <-chan RawEvent        { return eventCh }
func (*Source) Drain()                         { Drain() }
func (*Source) ContextAt(x, y float64) Context { return ContextAt(x, y) }
func (*Source) FrontmostContext() Context      { return FrontmostContext() }
func (*Source) SelectedText() string           { return SelectedText() }
func (*Source) Clipboard() string              { return Clipboard() }
func (*Source) CursorPos() (float64, float64)  { return CursorPos() }
func (*Source) OCRAt(x, y, w, h float64, p string) string {
	return OCRAt(x, y, w, h, p)
}
