package session

// deltaState tracks the last-emitted keyframe fields so we only re-emit app,
// window, and URL when they actually change. This is the delta compression:
// a long stint inside one window costs almost nothing.
type deltaState struct {
	app, bundle, window, url string
	seen                     bool
}

// diff reports which keyframe fields changed relative to the last call and then
// records c as the new baseline. On the very first call everything present is
// considered new.
func (d *deltaState) diff(c Context) (chApp, chWin, chURL bool) {
	first := !d.seen
	chApp = first || c.App != d.app || c.Bundle != d.bundle
	chWin = first || c.Window != d.window
	chURL = first || c.URL != d.url

	d.app, d.bundle, d.window, d.url = c.App, c.Bundle, c.Window, c.URL
	d.seen = true

	// Don't announce a field that is simply empty and stayed empty.
	if c.App == "" && c.Bundle == "" {
		chApp = false
	}
	if c.Window == "" {
		chWin = false
	}
	if c.URL == "" {
		chURL = false
	}
	return
}
