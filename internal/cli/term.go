package cli

import "os"

// isTerminal reports whether stdin is a terminal.
func isTerminal() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
