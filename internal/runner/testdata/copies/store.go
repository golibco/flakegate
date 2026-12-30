// Package copies holds test fixtures for running copies of a test side by
// side. It lives under testdata, so `go test ./...` skips it.
package copies

import (
	"fmt"
	"os"
	"time"
)

// RoundTrip writes data to path, waits a moment, and reads it back.
func RoundTrip(path, data string) error {
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		return err
	}
	time.Sleep(20 * time.Millisecond)
	got, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if string(got) != data {
		return fmt.Errorf("read %q back from %s, want %q", got, path, data)
	}
	return nil
}
