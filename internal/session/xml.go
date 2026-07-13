package session

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
	"time"
)

// fmtTime renders a duration as mm:ss.mmm, e.g. 00:05.400.
func fmtTime(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	ms := d.Milliseconds()
	return fmt.Sprintf("%02d:%02d.%03d", ms/60000, (ms%60000)/1000, ms%1000)
}

// esc XML-escapes text content / attribute values. xml.EscapeText handles
// &, <, >, ", ', and any characters that would be illegal in XML 1.0.
func esc(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func writeEvent(b *strings.Builder, e *Event) {
	b.WriteString(`    <event t="`)
	b.WriteString(fmtTime(e.T))
	b.WriteString(`" kind="`)
	b.WriteString(e.Kind)
	b.WriteString(`"`)
	if e.Trigger != "" {
		b.WriteString(` trigger="`)
		b.WriteString(esc(e.Trigger))
		b.WriteString(`"`)
	}
	if e.Kind == KindScroll && e.Delta {
		b.WriteString(` mode="delta"`)
	}
	if e.Kind == KindMark && e.Label != "" {
		b.WriteString(` label="`)
		b.WriteString(esc(e.Label))
		b.WriteString(`"`)
	}
	b.WriteString(">\n")

	switch e.Kind {
	case KindFocus:
		if e.NewApp && (e.Ctx.App != "" || e.Ctx.Bundle != "") {
			b.WriteString(`      <app name="`)
			b.WriteString(esc(e.Ctx.App))
			b.WriteString(`" bundle="`)
			b.WriteString(esc(e.Ctx.Bundle))
			b.WriteString("\"/>\n")
		}
		if e.NewWindow && e.Ctx.Window != "" {
			b.WriteString(`      <window title="`)
			b.WriteString(esc(e.Ctx.Window))
			b.WriteString("\"/>\n")
		}
		if e.NewURL && e.Ctx.URL != "" {
			b.WriteString("      <url>")
			b.WriteString(esc(e.Ctx.URL))
			b.WriteString("</url>\n")
		}
		writeSources(b, e.Sources)

	case KindClick, KindSnapshot:
		if e.Ctx.Role != "" || e.Ctx.Text != "" {
			b.WriteString(`      <pointing role="`)
			b.WriteString(esc(e.Ctx.Role))
			b.WriteString(`">`)
			b.WriteString(esc(e.Ctx.Text))
			b.WriteString("</pointing>\n")
		}
		writeSources(b, e.Sources)
		if e.OCR != "" || e.OCRImage != "" {
			b.WriteString(`      <ocr region="cursor"`)
			if e.OCRImage != "" {
				b.WriteString(` image="`)
				b.WriteString(esc(e.OCRImage))
				b.WriteString(`"`)
			}
			b.WriteString(">")
			b.WriteString(esc(e.OCR))
			b.WriteString("</ocr>\n")
		}
		fmt.Fprintf(b, "      <cursor x=\"%d\" y=\"%d\"/>\n", e.X, e.Y)

	case KindScroll:
		fmt.Fprintf(b, "      <cursor x=\"%d\" y=\"%d\"/>\n", e.X, e.Y)

	case KindSelection:
		writeSources(b, e.Sources)
		b.WriteString("      <selection>")
		b.WriteString(esc(e.Payload))
		b.WriteString("</selection>\n")

	case KindCopy:
		writeSources(b, e.Sources)
		b.WriteString("      <copy>")
		b.WriteString(esc(e.Payload))
		b.WriteString("</copy>\n")

	case KindValue:
		if e.Ctx.Role != "" {
			b.WriteString(`      <field role="`)
			b.WriteString(esc(e.Ctx.Role))
			b.WriteString("\"/>\n")
		}
		writeSources(b, e.Sources)
		b.WriteString("      <value>")
		b.WriteString(esc(e.Payload))
		b.WriteString("</value>\n")

	case KindDrag:
		writeSources(b, e.Sources)
		fmt.Fprintf(b, "      <drag fromX=\"%d\" fromY=\"%d\" toX=\"%d\" toY=\"%d\"/>\n",
			e.FromX, e.FromY, e.X, e.Y)

	case KindNote:
		b.WriteString("      <note>")
		b.WriteString(esc(e.Note))
		b.WriteString("</note>\n")

	case KindMark:
		// nothing inside; the label rides on the opening tag
	}

	b.WriteString("    </event>\n")
}

func writeSources(b *strings.Builder, sources []string) {
	if len(sources) == 0 {
		return
	}
	b.WriteString("      <sources>")
	b.WriteString(esc(strings.Join(sources, ", ")))
	b.WriteString("</sources>\n")
}

// WriteXML renders the full session document.
func (r *Recorder) WriteXML(w io.Writer, startedAt string) error {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	fmt.Fprintf(&b, "<gostcontext_session id=%q started_at=%q app_version=%q>\n",
		r.SessionID, startedAt, r.Version)

	b.WriteString("  <meta>\n")
	b.WriteString("    <legend>Event-driven timeline. A focus event is a keyframe carrying only the app/window/url fields that changed; clicks carry the element resolved under the cursor plus optional OCR; scrolls are cursor-only deltas.</legend>\n")
	b.WriteString("  </meta>\n")

	b.WriteString("  <timeline>\n")
	for _, e := range r.events {
		writeEvent(&b, e)
	}
	b.WriteString("  </timeline>\n")

	// Digest: a TL;DR an agent can read before the full timeline.
	s := r.Summary()
	b.WriteString("  <digest>\n")
	fmt.Fprintf(&b, "    <duration>%s</duration>\n", fmtTime(s.Duration))
	fmt.Fprintf(&b, "    <counts focus=\"%d\" clicks=\"%d\" scrolls=\"%d\" selections=\"%d\" copies=\"%d\" values=\"%d\" drags=\"%d\" screenshots=\"%d\" notes=\"%d\" marks=\"%d\"/>\n",
		s.Focus, s.Clicks, s.Scrolls, s.Selections, s.Copies, s.Values, s.Drags, s.Shots, s.Notes, s.Marks)
	if len(s.Apps) > 0 {
		b.WriteString("    <apps>\n")
		for _, a := range s.Apps {
			fmt.Fprintf(&b, "      <app>%s</app>\n", esc(a))
		}
		b.WriteString("    </apps>\n")
	}
	if len(s.URLs) > 0 {
		b.WriteString("    <urls>\n")
		for _, u := range s.URLs {
			fmt.Fprintf(&b, "      <url>%s</url>\n", esc(u))
		}
		b.WriteString("    </urls>\n")
	}
	b.WriteString("  </digest>\n")

	b.WriteString("</gostcontext_session>\n")
	_, err := io.WriteString(w, b.String())
	return err
}
