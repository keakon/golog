package golog

import (
	"errors"
	"testing"
)

// requireFileWriter is called immediately after a file writer constructor.
// On a GOOS without a real openLogFile implementation it skips the test when
// the constructor returned ErrUnsupportedPlatform, so the caller must not touch
// the returned writer. On a supported GOOS that sentinel, like any other error,
// fails the test.
func requireFileWriter(t testing.TB, err error) {
	t.Helper()

	if err == nil {
		return
	}
	if errors.Is(err, ErrUnsupportedPlatform) {
		if fileWriterSupported {
			t.Fatalf("file writer constructor returned ErrUnsupportedPlatform on a supported platform: %v", err)
		}
		t.Skipf("file writers are not supported on this platform: %v", err)
	}
	t.Fatalf("file writer constructor failed: %v", err)
}
