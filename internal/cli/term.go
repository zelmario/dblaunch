package cli

import (
	"os"

	"golang.org/x/term"
)

// isTerminal reports whether stdin is a terminal. A mode check is not
// enough: /dev/null is a character device too, and an agent or cron job
// running dblaunch exec with stdin from /dev/null must not get docker -t,
// which fails with "the input device is not a TTY".
func isTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd()))
}
