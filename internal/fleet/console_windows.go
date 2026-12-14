package fleet

import (
	"os"

	"golang.org/x/sys/windows"
)

// enableVT makes the Windows console speak the escape sequences a remote
// shell expects: arrow keys go out as sequences, colours and cursor
// movement coming back are interpreted.
func enableVT() (undo func()) {
	in, out := windows.Handle(os.Stdin.Fd()), windows.Handle(os.Stdout.Fd())
	var inMode, outMode uint32
	inErr := windows.GetConsoleMode(in, &inMode)
	outErr := windows.GetConsoleMode(out, &outMode)
	if inErr == nil {
		windows.SetConsoleMode(in, inMode|windows.ENABLE_VIRTUAL_TERMINAL_INPUT)
	}
	if outErr == nil {
		windows.SetConsoleMode(out, outMode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING)
	}
	return func() {
		if inErr == nil {
			windows.SetConsoleMode(in, inMode)
		}
		if outErr == nil {
			windows.SetConsoleMode(out, outMode)
		}
	}
}

// enableColours lets a plain Windows console window (the one a double click
// opens) show colours instead of printing the escape sequences.
func enableColours() {
	for _, f := range []*os.File{os.Stdout, os.Stderr} {
		var mode uint32
		if h := windows.Handle(f.Fd()); windows.GetConsoleMode(h, &mode) == nil {
			windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING)
		}
	}
}
