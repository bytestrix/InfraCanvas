package main

import (
	"os"
	"testing"
)

// TestMainDelegatesToExecute covers the tiny main package entry point without
// starting a server: --help makes Cobra print usage and return successfully.
func TestMainDelegatesToExecute(t *testing.T) {
	oldArgs := os.Args
	t.Cleanup(func() { os.Args = oldArgs })
	os.Args = []string{"infracanvas", "--help"}
	main()
}
