package common

import (
	"os"

	"github.com/moby/term"
)

// ClearScreen clears the screen and puts the cursor back to position 1,1
// Useful when printing output in an interval like podman stats.
// When the stdout is not a terminal this is a NOP.
func ClearScreen() {
	// Only write escape sequences when the output is a terminal.
	// moby/term: x/term IsTerminal is a false stub on Hurd.
	if term.IsTerminal(os.Stdout.Fd()) {
		// terminal escape control sequence to clear screen ([2J)
		// followed by putting the cursor to position 1,1 ([1;1H)
		os.Stdout.WriteString("\033[2J\033[1;1H")
	}
}
