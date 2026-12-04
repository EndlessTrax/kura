package main

import (
	"fmt"
	"os"
)

// Build metadata injected via -ldflags at release time.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	if _, err := fmt.Fprintf(os.Stderr, "kura %s (%s, %s): CLI not yet implemented\n", version, commit, date); err != nil {
		os.Exit(1)
	}
	os.Exit(1)
}
