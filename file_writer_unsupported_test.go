//go:build !unix && !windows

package golog

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// fileWriterSupported reports whether this GOOS has a real openLogFile
// implementation. This build uses the fail-closed open_log_file_other.go.
const fileWriterSupported = false

func TestFileWriterConstructorsReturnUnsupportedPlatform(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.log")

	t.Run("NewFileWriter", func(t *testing.T) {
		w, err := NewFileWriter(path)
		if !errors.Is(err, ErrUnsupportedPlatform) {
			t.Fatalf("NewFileWriter error = %v, want ErrUnsupportedPlatform", err)
		}
		if w != nil {
			t.Error("NewFileWriter returned a non-nil writer")
		}
	})

	t.Run("NewBufferedFileWriter", func(t *testing.T) {
		w, err := NewBufferedFileWriter(path)
		if !errors.Is(err, ErrUnsupportedPlatform) {
			t.Fatalf("NewBufferedFileWriter error = %v, want ErrUnsupportedPlatform", err)
		}
		if w != nil {
			t.Error("NewBufferedFileWriter returned a non-nil writer")
		}
	})

	t.Run("NewConcurrentFileWriter", func(t *testing.T) {
		w, err := NewConcurrentFileWriter(path)
		if !errors.Is(err, ErrUnsupportedPlatform) {
			t.Fatalf("NewConcurrentFileWriter error = %v, want ErrUnsupportedPlatform", err)
		}
		if w != nil {
			t.Error("NewConcurrentFileWriter returned a non-nil writer")
		}
	})

	t.Run("NewRotatingFileWriter", func(t *testing.T) {
		w, err := NewRotatingFileWriter(path, 1024, 2)
		if !errors.Is(err, ErrUnsupportedPlatform) {
			t.Fatalf("NewRotatingFileWriter error = %v, want ErrUnsupportedPlatform", err)
		}
		if w != nil {
			t.Error("NewRotatingFileWriter returned a non-nil writer")
		}
	})

	t.Run("NewTimedRotatingFileWriter", func(t *testing.T) {
		w, err := NewTimedRotatingFileWriter(path, RotateByDate, 2)
		if !errors.Is(err, ErrUnsupportedPlatform) {
			t.Fatalf("NewTimedRotatingFileWriter error = %v, want ErrUnsupportedPlatform", err)
		}
		if w != nil {
			t.Error("NewTimedRotatingFileWriter returned a non-nil writer")
		}
	})

	// The fail-closed open must not create the log file either. Timed rotation
	// appends a date suffix, so the whole directory has to stay empty.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("unsupported constructors created files: %v", entries)
	}

	// Invalid arguments are rejected before the platform check, so callers get
	// the parameter error instead of ErrUnsupportedPlatform, no writer, and no
	// file.
	invalid := []struct {
		name    string
		wantErr string
		open    func(path string) (bool, error)
	}{
		{
			name:    "Rotating maxSize 0",
			wantErr: "maxSize cannot be 0",
			open: func(path string) (bool, error) {
				w, err := NewRotatingFileWriter(path, 0, 2)
				return w != nil, err
			},
		},
		{
			name:    "Rotating backupCount 0",
			wantErr: "backupCount cannot be 0",
			open: func(path string) (bool, error) {
				w, err := NewRotatingFileWriter(path, 1024, 0)
				return w != nil, err
			},
		},
		{
			name:    "Timed rotating backupCount 0",
			wantErr: "backupCount cannot be 0",
			open: func(path string) (bool, error) {
				w, err := NewTimedRotatingFileWriter(path, RotateByDate, 0)
				return w != nil, err
			},
		},
		{
			name:    "Timed rotating invalid duration",
			wantErr: "invalid rotateDuration",
			open: func(path string) (bool, error) {
				w, err := NewTimedRotatingFileWriter(path, RotateDuration(2), 2)
				return w != nil, err
			},
		},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			hasWriter, err := tc.open(filepath.Join(dir, "test.log"))
			if err == nil {
				t.Fatalf("error = nil, want %q", tc.wantErr)
			}
			if err.Error() != tc.wantErr {
				t.Errorf("error = %q, want %q", err, tc.wantErr)
			}
			if errors.Is(err, ErrUnsupportedPlatform) {
				t.Errorf("parameter error was masked by ErrUnsupportedPlatform: %v", err)
			}
			if hasWriter {
				t.Error("constructor returned a non-nil writer")
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Errorf("invalid arguments created files: %v", entries)
			}
		})
	}
}
