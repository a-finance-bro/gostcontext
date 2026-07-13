// Package config holds the runtime settings for a capture session.
package config

import "time"

// Config controls what a session captures and where it lands.
type Config struct {
	OutputDir      string        // parent folder for session-<timestamp>/
	OCREnabled     bool          // run Apple Vision OCR when AX finds no text
	AlwaysOCR      bool          // OCR on every click, even when AX has text
	KeepScreens    bool          // also save the cursor-region PNGs
	RegionW        float64       // OCR crop width, in points, centered on cursor
	RegionH        float64       // OCR crop height
	ScrollInterval time.Duration // minimum gap between recorded scrolls
	OpenFinder     bool          // reveal the session folder when done
	Debug          bool          // write a raw + recorded event log for debugging
}

// Default returns the balanced defaults.
func Default() Config {
	return Config{
		OutputDir:      "sessions",
		OCREnabled:     true,
		KeepScreens:    true,
		RegionW:        480,
		RegionH:        220,
		ScrollInterval: time.Second,
		OpenFinder:     true,
	}
}
