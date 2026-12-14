//go:build !windows

package fleet

// enableVT is only needed on Windows; other terminals speak escape
// sequences already.
func enableVT() (undo func()) { return func() {} }

func enableColours() {}
