// Package testmain has its own TestMain, so the goroutine leak check cannot
// add one and leaves it unchecked.
package testmain

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(m.Run()) }

// TestLeaks leaves a goroutine running, which goes unreported here.
func TestLeaks(t *testing.T) {
	go func() { select {} }()
}
