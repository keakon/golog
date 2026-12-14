//go:build windows

package golog

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// longTestDir returns a directory whose absolute path is longer than the default
// 260 character Windows limit.
func longTestDir(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	component := strings.Repeat("d", 40)
	for i := 0; i < 6; i++ {
		dir = filepath.Join(dir, component)
	}
	if len(dir) < 248 {
		t.Fatalf("test directory is only %d bytes long, expected more than 248", len(dir))
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestExtendedPath(t *testing.T) {
	longTail := strings.Repeat("a", 200) + `\` + strings.Repeat("b", 100)
	long := `C:\` + longTail

	tests := []struct {
		name   string
		path   string
		prefix string
		ok     bool
	}{
		{name: "short path", path: `C:\tmp\test.log`},
		{name: "already extended", path: `\\?\C:\tmp\test.log`},
		{name: "already nt prefixed", path: `\??\C:\tmp\test.log`},
		{name: "device path", path: `\\.\` + longTail},
		{name: "long path", path: long, prefix: `\\?\C:\`, ok: true},
		{name: "long path with dot element", path: `C:\tmp\.\` + longTail, prefix: `\\?\C:\tmp\`, ok: true},
		{name: "long path with forward slashes", path: `C:/tmp/` + strings.Repeat("a", 200) + `/` + strings.Repeat("b", 100), prefix: `\\?\C:\tmp\`, ok: true},
		{name: "long unc path", path: `\\server\share\` + longTail, prefix: `\\?\UNC\server\share\`, ok: true},
	}

	for _, tc := range tests {
		got, ok := extendedPath(tc.path)
		if ok != tc.ok {
			t.Errorf("%s: extendedPath(%q) returned ok=%v, expected %v", tc.name, tc.path, ok, tc.ok)
		}
		if !ok {
			if got != tc.path {
				t.Errorf("%s: extendedPath(%q) = %q, expected it unchanged", tc.name, tc.path, got)
			}
			continue
		}
		if !strings.HasPrefix(got, tc.prefix) {
			t.Errorf("%s: extendedPath(%q) = %q, expected prefix %q", tc.name, tc.path, got, tc.prefix)
		}
		if strings.Contains(got, "/") {
			t.Errorf("%s: extended path %q still contains '/'", tc.name, got)
		}
	}
}

func TestExtendedPathRelative(t *testing.T) {
	wd, err := syscall.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(wd) {
		t.Skipf("working directory %q is not absolute", wd)
	}
	if len(wd) >= 240 {
		t.Skipf("working directory %q is already close to the limit", wd)
	}

	// Build a relative path whose absolute form crosses the 248-byte threshold.
	var b strings.Builder
	for b.Len() < 248-len(wd)+16 {
		b.WriteString("dir/")
	}
	rel := b.String() + "test.log"

	got, ok := extendedPath(rel)
	if !ok {
		t.Fatalf("extendedPath(%q) = %q, expected an extended-length path", rel, got)
	}
	if !strings.HasPrefix(got, `\\?\`) {
		t.Errorf("extendedPath(%q) = %q, expected an extended-length path", rel, got)
	}
	if !strings.HasSuffix(got, `test.log`) {
		t.Errorf("extendedPath(%q) = %q, expected it to keep the file name", rel, got)
	}
}

// TestExtendedPathRelativeUNC pins the exact result for a relative path that
// expands under a UNC working directory: the leading \\ of the expansion
// becomes \\?\UNC\, not a plain \\?\ prefix. TestExtendedPathRelativeFullPath
// covers the syscall.FullPath step.
func TestExtendedPathRelativeUNC(t *testing.T) {
	rel := `logs\` + strings.Repeat("a", 200) + `\` + strings.Repeat("b", 100)
	expanded := `\\server\share\` + rel
	want := `\\?\UNC\server\share\` + rel

	got, ok := extendedAbsolutePath(expanded)
	if !ok {
		t.Fatalf("extendedAbsolutePath(%q) = %q, expected an extended-length path", expanded, got)
	}
	if got != want {
		t.Errorf("extendedAbsolutePath(%q) = %q, expected %q", expanded, got, want)
	}
	if again, ok := extendedAbsolutePath(got); ok || again != got {
		t.Errorf("extendedAbsolutePath(%q) = %q, %v; expected an already extended path to stay unchanged", got, again, ok)
	}
}

// TestExtendedPathRelativeFullPath checks that extendedPath classifies the
// syscall.FullPath result rather than the relative spelling. On a host whose
// working directory is a UNC path this exercises relative-to-UNC end to end.
func TestExtendedPathRelativeFullPath(t *testing.T) {
	rel := strings.Repeat("d", 80) + `\` + strings.Repeat("e", 80) + `\` + strings.Repeat("f", 80) + `\test.log`
	expanded, err := syscall.FullPath(rel)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(expanded, `\\?\`) || strings.HasPrefix(expanded, `\??\`) || strings.HasPrefix(expanded, `\\.\`) {
		t.Skipf("working directory expands to the extended or device path %q", expanded)
	}
	var want string
	if strings.HasPrefix(expanded, `\\`) {
		want = `\\?\UNC\` + expanded[2:]
	} else {
		want = `\\?\` + expanded
	}
	got, ok := extendedPath(rel)
	if !ok {
		t.Fatalf("extendedPath(%q) = %q, expected an extended-length path", rel, got)
	}
	if got != want {
		t.Errorf("extendedPath(%q) = %q, expected the extended form %q of its expansion %q", rel, got, want, expanded)
	}
}

func TestExtendedPathDriveRelativeUsesResolvedLength(t *testing.T) {
	path := `C:sub\log.log`
	// A drive-relative path uses that drive's current directory, which can
	// differ from the process working directory. Model FullPath's result
	// directly rather than changing per-drive working-directory state.
	absolute := `C:\` + strings.Repeat("d", 240) + `\sub\log.log`
	if len(path) >= 248 {
		t.Fatalf("drive-relative path is %d bytes long, expected it below the threshold", len(path))
	}
	if len(absolute) < 248 {
		t.Fatalf("resolved path is only %d bytes long, expected it above the threshold", len(absolute))
	}

	var resolved string
	got, ok := extendedPathWithResolver(path, func(input string) (string, error) {
		resolved = input
		return absolute, nil
	})
	want := `\\?\` + absolute
	if resolved != path {
		t.Errorf("resolver received %q, expected the caller path %q", resolved, path)
	}
	if !ok || got != want {
		t.Errorf("extendedPathWithResolver(%q) = %q, %v; want %q, true", path, got, ok, want)
	}
}

// TestExtendedRetryPath pins the retry policy down as a pure function: only the
// length error of the CreateFile call may be retried, and only for a path whose
// conversion cannot change the target.
func TestExtendedRetryPath(t *testing.T) {
	dir := longTestDir(t)
	clean := filepath.Join(dir, "clean.log")
	lengthErr := &os.PathError{Op: "open", Path: clean, Err: errorFilenameExceededRange}

	tests := []struct {
		name string
		path string
		err  error
		ok   bool
	}{
		{name: "length error with clean path", path: clean, err: errorFilenameExceededRange, ok: true},
		{name: "wrapped length error", path: clean, err: lengthErr, ok: true},
		{name: "nil error", path: clean},
		{name: "path not found", path: clean, err: &os.PathError{Op: "open", Path: clean, Err: syscall.ERROR_PATH_NOT_FOUND}},
		{name: "access denied", path: clean, err: &os.PathError{Op: "open", Path: clean, Err: syscall.ERROR_ACCESS_DENIED}},
		{name: "trailing dot component", path: filepath.Join(dir, "dot.") + `\x.log`, err: errorFilenameExceededRange},
		{name: "trailing space component", path: filepath.Join(dir, "space ") + `\x.log`, err: errorFilenameExceededRange},
		{name: "dot dot component", path: dir + `\..\x.log`, err: errorFilenameExceededRange},
		{name: "already extended", path: `\\?\` + clean, err: errorFilenameExceededRange},
		{name: "device path", path: `\\.\` + strings.Repeat("d", 200) + `\` + strings.Repeat("e", 100), err: errorFilenameExceededRange},
		{name: "short path", path: `C:\tmp\short.log`, err: errorFilenameExceededRange},
	}

	for _, tc := range tests {
		got, ok := extendedRetryPath(tc.path, tc.err)
		if ok != tc.ok {
			t.Errorf("%s: extendedRetryPath(%q) returned ok=%v (path %q), expected %v", tc.name, tc.path, ok, got, tc.ok)
			continue
		}
		if !ok {
			if got != "" {
				t.Errorf("%s: extendedRetryPath(%q) returned %q with ok=false", tc.name, tc.path, got)
			}
			continue
		}
		if got == tc.path {
			t.Errorf("%s: retry path equals the caller path %q", tc.name, got)
		}
		if !strings.HasPrefix(got, `\\?\`) {
			t.Errorf("%s: retry path %q does not start with \\?", tc.name, got)
		}
	}
}

// TestOpenLogFileRetriesOnceOnLengthError drives the retry through the CreateFile
// hook, so it does not have to produce a real length error, and checks that the
// retry is a single no-follow attempt on the extended-length form.
func TestOpenLogFileRetriesOnceOnLengthError(t *testing.T) {
	dir := longTestDir(t)
	path := filepath.Join(dir, "retry.log")

	original := createFile
	defer func() { createFile = original }()

	var attempts []string
	createFile = func(p string) (syscall.Handle, error) {
		attempts = append(attempts, p)
		if len(attempts) == 1 {
			return syscall.InvalidHandle, &os.PathError{Op: "open", Path: p, Err: errorFilenameExceededRange}
		}
		return original(p)
	}

	f, err := openLogFile(path)
	if err != nil {
		t.Fatalf("openLogFile(%q) failed: %v", path, err)
	}
	if f.Name() != path {
		t.Errorf("f.Name() is %q, expected the caller path %q", f.Name(), path)
	}
	if _, err := f.Write([]byte("retried\n")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	if len(attempts) != 2 {
		t.Fatalf("made %d CreateFile attempts (%q), expected exactly 2", len(attempts), attempts)
	}
	if attempts[0] != path {
		t.Errorf("first attempt used %q, expected the caller path %q", attempts[0], path)
	}
	if !strings.HasPrefix(attempts[1], `\\?\`) {
		t.Errorf("retry used %q, expected an extended-length path", attempts[1])
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "retried\n" {
		t.Errorf("file content is %q, expected %q", content, "retried\n")
	}
}

// TestOpenLogFileRetryFailureReportsRetryError covers a failed retry: the second
// CreateFile call decides the error, so a permission problem on the
// extended-length spelling must not be reported as the initial length error.
// The returned *os.PathError keeps the caller path and mentions the initial
// error as context, while errors.Is matches the retry failure.
func TestOpenLogFileRetryFailureReportsRetryError(t *testing.T) {
	dir := longTestDir(t)
	path := filepath.Join(dir, "denied.log")
	initialErr := &os.PathError{Op: "open", Path: path, Err: errorFilenameExceededRange}

	original := createFile
	defer func() { createFile = original }()

	var attempts []string
	var retryErr error
	createFile = func(p string) (syscall.Handle, error) {
		attempts = append(attempts, p)
		if len(attempts) == 1 {
			return syscall.InvalidHandle, initialErr
		}
		retryErr = &os.PathError{Op: "open", Path: p, Err: syscall.ERROR_ACCESS_DENIED}
		return syscall.InvalidHandle, retryErr
	}

	_, err := openLogFile(path)
	if err == nil {
		t.Fatal("openLogFile succeeded, expected an error")
	}
	if !errors.Is(err, retryErr) {
		t.Errorf("openLogFile error %v does not wrap the retry error %v", err, retryErr)
	}
	if !errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
		t.Errorf("openLogFile error %v does not match the retry's ERROR_ACCESS_DENIED", err)
	}
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) {
		t.Fatalf("openLogFile error %T is not an *os.PathError", err)
	}
	if pathErr.Path != path {
		t.Errorf("*os.PathError.Path is %q, expected the caller path %q", pathErr.Path, path)
	}
	if text := err.Error(); !strings.Contains(text, initialErr.Error()) {
		t.Errorf("error %q does not keep the initial error %q as context", text, initialErr)
	}
	if len(attempts) != 2 {
		t.Fatalf("made %d CreateFile attempts (%q), expected exactly 2", len(attempts), attempts)
	}
	if !strings.HasPrefix(attempts[1], `\\?\`) {
		t.Errorf("retry used %q, expected an extended-length path", attempts[1])
	}
}

// TestOpenLogFileDoesNotRetryOtherErrors checks that errors which are not the
// CreateFile length error, and a failed handle check, are final.
func TestOpenLogFileDoesNotRetryOtherErrors(t *testing.T) {
	dir := longTestDir(t)
	path := filepath.Join(dir, "no-retry.log")

	tests := []struct {
		name   string
		handle syscall.Handle
		err    error
	}{
		{name: "path not found", handle: syscall.InvalidHandle, err: &os.PathError{Op: "open", Path: path, Err: syscall.ERROR_PATH_NOT_FOUND}},
		{name: "access denied", handle: syscall.InvalidHandle, err: &os.PathError{Op: "open", Path: path, Err: syscall.ERROR_ACCESS_DENIED}},
		{name: "handle check failure", handle: syscall.InvalidHandle},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			original := createFile
			defer func() { createFile = original }()

			attempts := 0
			createFile = func(p string) (syscall.Handle, error) {
				attempts++
				return tc.handle, tc.err
			}

			if _, err := openLogFile(path); err == nil {
				t.Fatal("openLogFile succeeded, expected an error")
			} else if tc.err != nil && !strings.Contains(err.Error(), tc.err.Error()) {
				t.Errorf("openLogFile returned %v, expected the original error %v", err, tc.err)
			}
			if attempts != 1 {
				t.Errorf("made %d CreateFile attempts, expected exactly 1", attempts)
			}
		})
	}
}

// TestOpenLogFileKeepsWin32Normalization checks that a caller path Windows can
// resolve goes through Win32 path translation: a trailing dot or space in the
// file name reaches the normalized name instead of a literal one, exactly once,
// without a retry.
//
// A Go runtime that opens long paths in extended-length form has no normalization
// to preserve, so the probe below detects such a runtime and skips.
func TestOpenLogFileKeepsWin32Normalization(t *testing.T) {
	dir := longTestDir(t)

	probe, err := os.OpenFile(filepath.Join(dir, "probe.log."), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		t.Skipf("long paths are not available in this process: %v", err)
	}
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	if containsName(readDirNames(t, dir), "probe.log.") {
		t.Skip("this Go runtime opens long paths in extended-length form, which does not normalize names")
	}

	original := createFile
	defer func() { createFile = original }()

	tests := []struct {
		name string
		file string
		want string
	}{
		{name: "trailing dot", file: "dot.log.", want: "dot.log"},
		{name: "trailing space", file: "space.log ", want: "space.log"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			attempts := 0
			createFile = func(p string) (syscall.Handle, error) {
				attempts++
				return original(p)
			}

			path := filepath.Join(dir, tc.file)
			f, err := openLogFile(path)
			if err != nil {
				t.Fatalf("openLogFile(%q) failed: %v", path, err)
			}
			if _, err := f.Write([]byte("normalized\n")); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			if attempts != 1 {
				t.Errorf("made %d CreateFile attempts, expected the Win32-normalized path to work in one", attempts)
			}

			names := readDirNames(t, dir)
			if !containsName(names, tc.want) {
				t.Fatalf("directory holds %q, expected the normalized name %q", names, tc.want)
			}
			if containsName(names, tc.file) {
				t.Fatalf("directory holds the literal name %q; Win32 normalization was skipped", tc.file)
			}
		})
	}
}

// TestNewFileWriterSync checks the access rights of the public NewFileWriter
// handle on Windows: File.Sync calls FlushFileBuffers, which requires write
// access beyond FILE_APPEND_DATA. The append-only access mask requests the same
// rights as os.OpenFile with O_WRONLY|O_APPEND except FILE_WRITE_DATA.
func TestNewFileWriterSync(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sync.log")
	f, err := NewFileWriter(path)
	if err != nil {
		t.Fatalf("NewFileWriter(%q) failed: %v", path, err)
	}
	if _, err := f.Write([]byte("synced\n")); err != nil {
		f.Close()
		t.Fatalf("Write failed: %v", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		t.Fatalf("Sync failed: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "synced\n" {
		t.Errorf("file content is %q, expected %q", content, "synced\n")
	}
}

func readDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func containsName(names []string, name string) bool {
	for _, candidate := range names {
		if candidate == name {
			return true
		}
	}
	return false
}
