//go:build !windows

package containers

import (
	"context"
	"os"
	"os/signal"

	"github.com/moby/term"
	sig "go.podman.io/podman/v6/pkg/signal"
)

func makeRawTerm(stdin *os.File) (*term.State, error) {
	// moby/term rather than golang.org/x/term: x/term has no Hurd
	// support (MakeRaw/GetSize are stubs there), which silently
	// disabled raw mode and resize for remote attach on Hurd.
	return term.MakeRaw(stdin.Fd())
}

func notifyWinChange(_ context.Context, winChange chan os.Signal, _ *os.File, _ *os.File) {
	signal.Notify(winChange, sig.SIGWINCH)
}

func getTermSize(stdin *os.File, _ *os.File) (width, height int, err error) {
	ws, err := term.GetWinsize(stdin.Fd())
	if err != nil {
		return 0, 0, err
	}
	return int(ws.Width), int(ws.Height), nil
}
