package session

import (
	"bytes"
	"encoding/xml"
	"strings"
	"testing"
	"time"
)

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func newRec() *Recorder {
	return NewRecorder(time.Now(), time.Second, "session-test", "0.1.0")
}

func TestFmtTime(t *testing.T) {
	cases := map[time.Duration]string{
		0:         "00:00.000",
		ms(5400):  "00:05.400",
		ms(65000): "01:05.000",
		ms(-10):   "00:00.000",
	}
	for d, want := range cases {
		if got := fmtTime(d); got != want {
			t.Errorf("fmtTime(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestDeltaSuppression(t *testing.T) {
	var d deltaState
	c := Context{App: "Chrome", Bundle: "com.google.Chrome", Window: "A", URL: "https://x/1"}

	if a, w, u := d.diff(c); !a || !w || !u {
		t.Fatalf("first diff should mark all present fields changed, got %v %v %v", a, w, u)
	}
	if a, w, u := d.diff(c); a || w || u {
		t.Fatalf("identical context should be fully suppressed, got %v %v %v", a, w, u)
	}
	c.URL = "https://x/2"
	if a, w, u := d.diff(c); a || w || !u {
		t.Fatalf("only URL changed, got app=%v win=%v url=%v", a, w, u)
	}
}

func TestFirstEventEmitsSessionStart(t *testing.T) {
	r := newRec()
	r.Click(ms(100), Context{App: "Finder", Bundle: "com.apple.finder", Window: "Home"}, 10, 20, "", "")
	if len(r.events) != 2 {
		t.Fatalf("expected focus + click, got %d events", len(r.events))
	}
	if r.events[0].Kind != KindFocus || r.events[0].Trigger != "session_start" {
		t.Fatalf("first event should be a session_start focus, got %+v", r.events[0])
	}
	if r.events[1].Kind != KindClick {
		t.Fatalf("second event should be the click, got %q", r.events[1].Kind)
	}
}

func TestClickOCRAddsSource(t *testing.T) {
	r := newRec()
	r.Click(ms(200), Context{App: "Chrome", Role: "AXButton", Text: "Buy"}, 5, 5,
		"Card declined", "screenshots/click-00_00_200.png")
	click := r.events[len(r.events)-1]
	if strings.Join(click.Sources, ",") != "ax,ocr" {
		t.Fatalf("expected ax,ocr sources, got %v", click.Sources)
	}
	if r.Summary().Shots != 1 {
		t.Fatalf("expected 1 screenshot counted, got %d", r.Summary().Shots)
	}
}

func TestScrollRateLimit(t *testing.T) {
	r := newRec()
	ctx := Context{App: "Chrome", Window: "Docs"}
	if !r.Scroll(ms(0), ctx, 1, 1) {
		t.Fatal("first scroll should emit")
	}
	if r.Scroll(ms(300), ctx, 1, 1) {
		t.Fatal("scroll inside the 1s window should be suppressed")
	}
	if !r.Scroll(ms(1100), ctx, 1, 1) {
		t.Fatal("scroll after the interval should emit")
	}
	if r.Summary().Scrolls != 2 {
		t.Fatalf("expected 2 scrolls recorded, got %d", r.Summary().Scrolls)
	}
}

func TestDigestCounts(t *testing.T) {
	r := newRec()
	r.Click(ms(100), Context{App: "Chrome", Window: "A", URL: "https://a"}, 1, 1, "", "")
	r.Scroll(ms(1200), Context{App: "Chrome", Window: "A", URL: "https://a"}, 1, 1)
	r.Click(ms(2000), Context{App: "Code", Window: "B", URL: ""}, 2, 2, "", "")

	s := r.Summary()
	if s.Clicks != 2 || s.Scrolls != 1 {
		t.Fatalf("counts wrong: clicks=%d scrolls=%d", s.Clicks, s.Scrolls)
	}
	if len(s.Apps) != 2 {
		t.Fatalf("expected 2 distinct apps, got %v", s.Apps)
	}
	if len(s.URLs) != 1 || s.URLs[0] != "https://a" {
		t.Fatalf("expected 1 url https://a, got %v", s.URLs)
	}
}

func TestManualActionsAndAppendHook(t *testing.T) {
	r := newRec()
	var seen []string
	r.OnAppend = func(e *Event) { seen = append(seen, e.Kind) }

	r.Click(ms(100), Context{App: "Chrome", Window: "A"}, 1, 1, "", "")
	r.Note(ms(500), "declines with a valid card")
	r.Note(ms(600), "") // empty note is ignored
	r.Mark(ms(900), "bug")
	r.Snapshot(ms(1200), Context{App: "Chrome", Window: "A", Role: "AXStaticText", Text: "err"},
		2, 2, "some text", "screenshots/snap-00_01_200.png")

	s := r.Summary()
	if s.Notes != 1 || s.Marks != 1 {
		t.Fatalf("expected 1 note + 1 mark, got notes=%d marks=%d", s.Notes, s.Marks)
	}
	if s.Shots != 1 {
		t.Fatalf("snapshot should count as a screenshot, got %d", s.Shots)
	}
	// focus(session_start) + click + note + mark + snapshot = 5 appends (empty note skipped)
	want := []string{KindFocus, KindClick, KindNote, KindMark, KindSnapshot}
	if strings.Join(seen, ",") != strings.Join(want, ",") {
		t.Fatalf("append hook order = %v, want %v", seen, want)
	}
}

func TestWriteXMLIsWellFormed(t *testing.T) {
	r := newRec()
	// Include characters that must be escaped, plus an app/window change.
	r.Click(ms(120), Context{App: "Google Chrome", Bundle: "com.google.Chrome",
		Window: "Checkout — Storefront", URL: "https://app.example.com/checkout?a=1&b=2",
		Role: "AXStaticText", Text: `Card was declined <code 402> & "retry"`}, 640, 470,
		"Card was declined (code 402). · Place order", "screenshots/click-00_00_120.png")
	r.Scroll(ms(1300), Context{App: "Google Chrome", Bundle: "com.google.Chrome",
		Window: "Checkout — Storefront", URL: "https://app.example.com/checkout?a=1&b=2"}, 640, 500)

	var buf bytes.Buffer
	if err := r.WriteXML(&buf, "2026-07-09T09:59:06Z"); err != nil {
		t.Fatal(err)
	}
	out := buf.String()

	// Must be parseable XML.
	if err := xml.NewDecoder(strings.NewReader(out)).Decode(new(struct {
		XMLName xml.Name
	})); err != nil {
		// Decode into a generic tree instead to fully validate well-formedness.
		d := xml.NewDecoder(strings.NewReader(out))
		for {
			_, err := d.Token()
			if err != nil {
				if err.Error() == "EOF" {
					break
				}
				t.Fatalf("XML not well-formed: %v", err)
			}
		}
	}

	for _, needle := range []string{
		`kind="focus"`, `trigger="session_start"`,
		`<window title="Checkout — Storefront"/>`,
		`kind="click"`, `<pointing role="AXStaticText">`,
		`<sources>ax, ocr</sources>`, `<ocr region="cursor"`,
		`mode="delta"`, `<digest>`, `<counts focus="1" clicks="1" scrolls="1"`,
	} {
		if !strings.Contains(out, needle) {
			t.Errorf("XML missing %q", needle)
		}
	}
	// Raw special characters must not appear unescaped in the text.
	if strings.Contains(out, `<code 402>`) {
		t.Error("special characters were not escaped")
	}
}
