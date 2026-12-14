//go:build unix

package golog

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// TestOpenLogFileRejectsFinalSymlink checks that O_NOFOLLOW rejects a symbolic
// link in the final path component with the platform's errno.
func TestOpenLogFileRejectsFinalSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.log")
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.log")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symbolic links are not available: %v", err)
	}

	assertOpenLogFileRefused(t, link, finalSymlinkErrno, "final component is a symbolic link")
}

// TestOpenLogFileRejectsSymlinkLoop checks an ELOOP that comes from a link in a
// parent directory, where the final component is never reached.
func TestOpenLogFileRejectsSymlinkLoop(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink("loop", filepath.Join(dir, "loop")); err != nil {
		t.Skipf("symbolic links are not available: %v", err)
	}

	assertOpenLogFileRefused(t, filepath.Join(dir, "loop", "test.log"), syscall.ELOOP, "too many levels of symbolic links")
}

// TestOpenLogFileRejectsTooManySymlinks checks the ELOOP of an acyclic chain
// that exceeds the platform limit: the final component is a regular file and
// one layer of the chain opens normally.
func TestOpenLogFileRejectsTooManySymlinks(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "real"), 0700); err != nil {
		t.Fatal(err)
	}

	const links = 64
	for i := links - 1; i >= 0; i-- {
		target := "real"
		if i < links-1 {
			target = strconv.Itoa(i + 1)
		}
		if err := os.Symlink(target, filepath.Join(dir, strconv.Itoa(i))); err != nil {
			t.Skipf("symbolic links are not available: %v", err)
		}
	}

	one := filepath.Join(dir, strconv.Itoa(links-1), "test.log")
	f, err := openLogFile(one)
	if err != nil {
		t.Fatalf("openLogFile(%q) through one link failed: %v", one, err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	assertOpenLogFileRefused(t, filepath.Join(dir, "0", "test.log"), syscall.ELOOP, "too many levels of symbolic links")
}

// assertOpenLogFileRefused checks the contract shared by all paths: errors.Is
// reaches errno, errors.As reaches the open *os.PathError with the caller path,
// and the wrapper message names the cause without attributing every ELOOP to a
// symbolic link loop.
func assertOpenLogFileRefused(t *testing.T, path string, errno syscall.Errno, cause string) {
	t.Helper()

	f, err := openLogFile(path)
	if err == nil {
		f.Close()
		t.Fatalf("openLogFile(%q) opened a symbolic link path", path)
	}
	if !errors.Is(err, errno) {
		t.Errorf("error %v does not match %v", err, errno)
	}
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) {
		t.Fatalf("error %T is not an *os.PathError", err)
	}
	if pathErr.Op != "open" {
		t.Errorf("PathError.Op is %q, expected %q", pathErr.Op, "open")
	}
	if pathErr.Path != path {
		t.Errorf("PathError.Path is %q, expected the caller path %q", pathErr.Path, path)
	}
	if wrapper := strings.TrimSuffix(err.Error(), pathErr.Error()); !strings.Contains(wrapper, cause) {
		t.Errorf("error message %q does not name %q", wrapper, cause)
	}
}
