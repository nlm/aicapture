// Command checktls tells whether the built-in probes can read programs. It
// only looks at the files and doesn't run them.
package main

import (
	"fmt"
	"os"

	"github.com/nlm/aicapture/internal/bundledtls"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: checktls program...")
		os.Exit(2)
	}
	failed := false
	for _, path := range os.Args[1:] {
		targets, err := bundledtls.Locate(path)
		if err != nil {
			failed = true
			fmt.Printf("FAIL %s: %v\n", path, err)
			continue
		}
		fmt.Printf("OK %s: %s\n", path, targets[0].Library)
	}
	if failed {
		os.Exit(1)
	}
}
