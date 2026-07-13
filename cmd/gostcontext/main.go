// Command gostcontext records an event-driven, agent-readable XML timeline of
// what you do on screen: it taps clicks and scrolls, resolves what sits under
// the cursor via the Accessibility API, and OCRs the pixels around it with
// Apple Vision. No microphone, no speech-to-text, no runtime to install.
//
// It is a thin host over the embeddable capture engine in the capture package.
package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/a-finance-bro/gostcontext/capture"
)

// Pin the main goroutine to the main OS thread so InstallTap and HostRunLoop
// share one run loop.
func init() { capture.LockMainThread() }

func main() {
	cfg := parseFlags()
	opts := capture.Options{
		OutputDir:       cfg.OutputDir,
		OCR:             cfg.OCREnabled,
		AlwaysOCR:       cfg.AlwaysOCR,
		KeepScreenshots: cfg.KeepScreens,
		RegionW:         cfg.RegionW,
		RegionH:         cfg.RegionH,
		ScrollInterval:  cfg.ScrollInterval,
	}
	if cfg.Debug {
		f, err := os.Create("gostcontext-debug.log")
		if err != nil {
			fmt.Fprintln(os.Stderr, "could not open debug log:", err)
			os.Exit(1)
		}
		defer f.Close()
		opts.DebugLog = f
		abs, _ := filepath.Abs("gostcontext-debug.log")
		fmt.Printf("debug log → %s\n", abs)
	}
	eng := capture.New(opts)

	if err := eng.InstallTap(); err != nil {
		fmt.Fprintln(os.Stderr, permsHelp)
		os.Exit(1)
	}
	dir, err := eng.Start()
	if err != nil {
		fmt.Fprintln(os.Stderr, "could not start session:", err)
		os.Exit(1)
	}

	fmt.Printf("● recording — %s\n  press Enter to stop\n", dir)

	// Any line on stdin ends the run: unblock the run loop, then finalize.
	go func() {
		bufio.NewReader(os.Stdin).ReadString('\n')
		eng.StopHostLoop()
	}()
	eng.HostRunLoop() // blocks on the main thread until stdin closes the loop

	res, err := eng.Stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "could not write session:", err)
		os.Exit(1)
	}

	printSummary(res)
	if cfg.OpenFinder {
		_ = exec.Command("open", res.Dir).Run()
	}
}

func printSummary(res capture.Result) {
	ms := res.Duration.Milliseconds()
	fmt.Printf("\n✓ session saved\n")
	fmt.Printf("  path         %s\n", res.XMLPath)
	fmt.Printf("  length       %02d:%02d\n", ms/60000, (ms%60000)/1000)
	fmt.Printf("  focus/click/scroll   %d / %d / %d\n", res.Focus, res.Clicks, res.Scrolls)
	fmt.Printf("  selections/copies/values/drags   %d / %d / %d / %d\n",
		res.Selections, res.Copies, res.Values, res.Drags)
	fmt.Printf("  screenshots  %d\n", res.Screenshots)
	fmt.Printf("  apps / urls  %d / %d\n", len(res.Apps), len(res.URLs))
}

const permsHelp = `could not start the event tap.

gostcontext needs two macOS permissions. Add your terminal under:
  System Settings → Privacy & Security → Accessibility     (required — read the UI + tap events)
  System Settings → Privacy & Security → Screen Recording  (for the OCR crops)

then run it again.`
