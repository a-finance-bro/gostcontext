#ifndef GOST_BRIDGE_H
#define GOST_BRIDGE_H

// Installs a passive (listen-only) Quartz event tap for mouse-down and
// scroll-wheel events on the current run loop. Returns 0 on success, -1 if the
// tap could not be created (almost always missing Accessibility permission).
int gostStartEventTap(void);

// Runs the current thread's CFRunLoop. Blocks until gostStopRunLoop().
void gostRunLoop(void);

// Stops the run loop started by gostRunLoop().
void gostStopRunLoop(void);

// Writes the current mouse location (global, top-left origin, points) to *x/*y.
void gostCursorPos(double *x, double *y);

// Resolves the frontmost application and its focused window (app, bundle,
// window, url) via the Accessibility API, independent of the cursor. Returns a
// malloc'd UTF-8 JSON object; the caller frees it. Used to give an app/focus
// switch its context.
char *gostFrontmostContext(void);

// Resolves the on-screen UI element at the given global (top-left origin)
// coordinates via the Accessibility API and returns a malloc'd UTF-8 JSON
// object: {app,bundle,window,url,role,text}. Missing fields are omitted. The
// caller owns the returned buffer and must free() it. Returns NULL only on
// allocation failure.
char *gostContextAt(double x, double y);

// Returns the selected text of the system-wide focused element as a malloc'd
// UTF-8 string (caller frees); empty if there is no selection.
char *gostSelectedText(void);

// Returns the general pasteboard's string contents as a malloc'd UTF-8 string
// (caller frees); empty if none.
char *gostClipboard(void);

// Captures a w x h screen region centered on (x,y), runs on-device Apple Vision
// text recognition over it, and returns the recognized lines joined by " . " as
// a malloc'd UTF-8 string (caller frees). If pngPath is non-empty the captured
// region is also written there as a PNG. Returns an empty string if capture is
// unavailable (e.g. missing Screen Recording permission).
char *gostOCRAt(double x, double y, double w, double h, const char *pngPath);

#endif
