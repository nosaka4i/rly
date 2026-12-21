package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const activityName = "activity.log"

// logActivity appends one line to .rly/activity.log: time, command,
// outcome, detail. Without a project (a project-less push --file) there is
// nowhere to log. A failure to log is a warning, never a failed transfer.
func logActivity(p *Project, command, outcome, detail string) {
	if p == nil {
		return
	}
	line := fmt.Sprintf("%s %-11s %-8s %s\n", time.Now().Format(time.RFC3339), command, outcome, detail)
	path := filepath.Join(p.RlyDir, activityName)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err == nil {
		_, err = f.WriteString(line) // one write per line, so lines never interleave
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "rly: warning: can't write %s: %v\n", path, err)
	}
}

// fileSize renders a local file's size for messages, or "?" if unknown.
func fileSize(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return "?"
	}
	return formatSize(fi.Size())
}
