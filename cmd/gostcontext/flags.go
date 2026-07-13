package main

import (
	"flag"
	"time"

	"github.com/a-finance-bro/gostcontext/internal/config"
)

// parseFlags builds a Config from the command line, starting from the balanced
// defaults.
func parseFlags() config.Config {
	cfg := config.Default()

	flag.StringVar(&cfg.OutputDir, "output", cfg.OutputDir, "parent folder for the session")
	noOCR := flag.Bool("no-ocr", false, "disable Apple Vision OCR of the cursor region")
	flag.BoolVar(&cfg.AlwaysOCR, "always-ocr", false, "OCR every click, even when Accessibility already has text")
	noShots := flag.Bool("no-screenshots", false, "OCR but do not keep the region PNGs")
	noOpen := flag.Bool("no-open", false, "do not reveal the session folder when done")
	flag.BoolVar(&cfg.Debug, "debug", false, "write gostcontext-debug.log with every raw + recorded event")
	scrollMS := flag.Int("scroll-interval", int(cfg.ScrollInterval/time.Millisecond),
		"minimum gap between recorded scrolls, in milliseconds")
	flag.Float64Var(&cfg.RegionW, "region-w", cfg.RegionW, "OCR crop width in points")
	flag.Float64Var(&cfg.RegionH, "region-h", cfg.RegionH, "OCR crop height in points")
	flag.Parse()

	if *noOCR {
		cfg.OCREnabled = false
	}
	if *noShots {
		cfg.KeepScreens = false
	}
	if *noOpen {
		cfg.OpenFinder = false
	}
	cfg.ScrollInterval = time.Duration(*scrollMS) * time.Millisecond
	return cfg
}
