// Command rly relays short-term project assets between two machines over
// existing ssh access: it pushes logs and live state from the machine
// running the code to the one where an AI coding agent works, and pulls
// files such as mockups back. See docs/design.md.
package main

import (
	"fmt"
	"os"

	"github.com/nosaka4i/rly/cmd"
)

func main() {
	if err := cmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "rly:", err)
		os.Exit(1)
	}
}
