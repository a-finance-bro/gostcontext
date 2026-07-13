# gostcontext

**gostcontext is a lightweight, dependency-free macOS tool that records what you
do on screen as a compact, timestamped XML timeline an AI or text tool can read
directly.**

Instead of a screen recording, it captures the *structure* of a session: every
click, scroll, text selection, copy, field edit, and app or window switch,
resolved to what was actually there — the app, the window, the URL, the
accessibility element and its text under the cursor, and an on-device OCR of the
surrounding pixels. The result is a single delta-compressed file: precise, tiny
next to video, and immediately consumable by a language model.

It ships as both a command-line tool and an embeddable Go package. Good for bug
reports, QA runs, walkthroughs, or handing a coding agent exactly what happened.

```xml
<event t="00:06.400" kind="click">
  <pointing role="AXStaticText">Card was declined (code 402).</pointing>
  <sources>ax, ocr</sources>
  <ocr region="cursor" image="screenshots/click-00_06_400.png">Card was declined (code 402). · Place order</ocr>
  <cursor x="638" y="448"/>
</event>
```

## Contents

- [How it works](#how-it-works)
- [What it captures](#what-it-captures)
- [Use it as a library](#use-it-as-a-library)
- [Install & CLI](#install--cli)
- [Output format](#output-format)
- [Permissions](#permissions)
- [Architecture](#architecture)
- [Limitations](#limitations)
- [Roadmap](#roadmap)

## How it works

- **Event-driven, not polling.** A passive Quartz event tap reacts to real mouse,
  scroll, and copy events; an `NSWorkspace` observer catches app switches; and a
  per-app Accessibility observer catches in-app changes that fire no OS event —
  window/tab/title switches, text selections, and focused-field edits. Nothing is
  recorded when nothing happens, and fast interactions are never missed.
- **Cursor-keyed resolution.** On each click, the Accessibility API resolves the
  exact element under the pointer — its role and text — plus the owning window and
  application. App and tab switches resolve the newly-frontmost window instead.
- **On-device OCR, only when needed.** When Accessibility already has the text
  under the cursor, the expensive OCR pass is skipped. Otherwise a tight region
  around the cursor is captured with **ScreenCaptureKit** and read locally by
  **Apple Vision**, reaching text the accessibility tree can't: canvas, native
  rendering, images, video tiles.
- **Delta compression.** App, window, and URL are written once as a `focus`
  keyframe and re-emitted only when they change, so a long stint in one place
  costs almost nothing.
- **One file out.** Everything becomes a single `session.xml` plus a short
  `<digest>` summary, designed to be read directly by a text model.

## What it captures

| Layer | What it reads | When |
|---|---|---|
| **ax**  | front app · window title · URL · the element under the cursor (role + text) | every event |
| **ocr** | a screenshot cropped around the cursor, read locally by Apple Vision | clicks + snapshots (configurable) |

Event kinds: `focus` (app/window/tab/URL change), `click`, `scroll` (coalesced to
its settled end), `selection` (highlighted text), `copy` (⌘C/⌘X), `value` (a
focused field's edit), and `drag`, plus the caller-driven `note`, `snapshot`, and
`mark`. The keyboard is tapped only for the copy chord — no general keystrokes.

## Use it as a library

The capture engine is a public package — `github.com/a-finance-bro/gostcontext/capture`
— that you can drive from your own program:

```go
import "github.com/a-finance-bro/gostcontext/capture"

func init() { capture.LockMainThread() } // the input tap lives on the main run loop

eng := capture.New(capture.Options{
    OutputDir: "sessions", OCR: true, KeepScreenshots: true,
    RegionW: 480, RegionH: 220, ScrollInterval: time.Second,
    // Called for every recorded event as it happens — wire it to a live view.
    OnEvent: func(ev capture.Event) { log.Printf("%s %s", ev.T, ev.Kind) },
})
if err := eng.InstallTap(); err != nil { /* Accessibility not granted */ }

dir, _ := eng.Start()                     // begin a session
eng.Note("declines with a valid card")    // inject data at the current timepoint
eng.Snapshot()                            // force a screenshot + OCR now
eng.Mark("bug")                           // bookmark
res, _ := eng.Stop()                      // finalize → writes session.xml
```

**One thing to know — the run loop.** The macOS input tap must be serviced by a
`CFRunLoop` on the **main thread**. An app that already runs a main-thread run
loop just calls `InstallTap()` and then `Start()` / `Stop()`. A headless program
runs the loop itself: `HostRunLoop()` blocks the main thread and `StopHostLoop()`
returns it. All engine methods are goroutine-safe — recorder state lives behind a
single worker — so you can drive it from HTTP handlers or UI callbacks.

Settings can be changed between sessions with `SetOptions`, including per-kind
capture toggles and OCR behavior. A complete runnable example that embeds the
engine behind a web control panel lives in
[gostcontext-ui](../gostcontext-ui).

## Install & CLI

Requires macOS (Apple Silicon or Intel) and Go 1.21+.

```bash
go get github.com/a-finance-bro/gostcontext/capture   # library

git clone https://github.com/a-finance-bro/gostcontext.git   # CLI
cd gostcontext && go build -o bin/gostcontext ./cmd/gostcontext
./bin/gostcontext            # start recording; press Enter to stop
```

Run it, work and click around normally, then press **Enter**. It writes the
session to `sessions/session-<timestamp>/`, prints the path and metrics, and
reveals the folder in Finder.

Flags: `-output DIR` · `-no-ocr` · `-always-ocr` · `-no-screenshots` · `-no-open` ·
`-scroll-interval MS` · `-region-w` / `-region-h` (default 480×220).

## Output format

A session is a single `session.xml`:

- `<event kind="focus">` — a keyframe when the app, window, or URL changes,
  carrying only the fields that changed (the first is tagged `session_start`).
- `<event kind="click">` — a `<pointing>` element (AX role + text), the
  `<sources>` that contributed, an optional `<ocr>` block, and the `<cursor>`.
- `<event kind="scroll" mode="delta">` — a cursor-only delta.
- `<event kind="selection">` / `kind="copy"` / `kind="value">` — highlighted,
  copied, and edited text, each carrying the text.
- `<event kind="drag">` — a mouse drag with its `fromX/fromY` and `toX/toY`.
- `<event kind="note">` / `kind="mark"` / `kind="snapshot"` — caller-inserted.
- `<digest>` — duration, per-kind counts, and the distinct apps and URLs touched.

See [`examples/sample_session.xml`](examples/sample_session.xml) for a full run,
generated from the real recorder code path.

## Permissions

Grant these to the terminal or app you run from, under **System Settings →
Privacy & Security**:

- **Accessibility** — required, to tap events and read the UI under the cursor.
- **Screen Recording** — for the OCR crops.

Without Accessibility the event tap can't start and the tool says exactly what to
enable. Without Screen Recording it still records events; the OCR text is empty.

## Architecture

```
capture/             public engine — the API you import
cmd/gostcontext      the command-line tool
internal/macos       cgo bridge to the native frameworks (the only C in the tree)
internal/session     pure-Go timeline: events, delta compression, XML, digest
internal/config      runtime settings
```

The native surface is small and lives in `internal/macos/bridge.m`:

- **CoreGraphics** — a listen-only `CGEventTap` for mouse, scroll, and the copy
  chord, plus the cursor position.
- **AppKit / NSWorkspace** — app-activation notifications, the pasteboard, and
  process → app-name resolution.
- **ApplicationServices / AXUIElement** — element-at-position, role, text, window
  title, URL, selection, and a per-app `AXObserver` for window/tab/selection/value
  changes.
- **ScreenCaptureKit** — the cursor-region screenshot (per-display, Retina-aware).
- **Vision** — `VNRecognizeTextRequest` for on-device OCR.

Everything above that line is ordinary Go. `internal/session` has no macOS
dependencies, so the timeline logic is fully unit-tested (`go test ./...`).

## Limitations

- **macOS only** — it binds the native frameworks directly.
- **URLs are best-effort.** They come from the browser's accessibility tree
  (`AXURL`), which Chromium and Safari expose but not every app does.
- **Editor context is accessibility-based** — solid for the element and text under
  the cursor; a companion editor extension would give exact file + line.
- **Browser tab switches** emit no input event; they're caught best-effort via the
  app's title/window AX observer, otherwise on the next interaction.
- **In-app AX notifications vary by app** — the selection / value / window observer
  is best-effort, and some apps expose less than others.

## Roadmap

- An optional redaction pass — skip secure fields and scrub emails, card numbers,
  and tokens from OCR and AX text before writing.
- Companion editor / browser extensions for exact file·line and tab·URL.
- Per-app extraction rules.

## License

MIT
