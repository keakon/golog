//go:build windows

package golog

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// errorFilenameExceededRange is ERROR_FILENAME_EXCED_RANGE, "The filename or
// extension is too long". The syscall package does not export this code.
const errorFilenameExceededRange = syscall.Errno(206)

// fileWriteEA is FILE_WRITE_EA. The syscall package does not export this access
// right through the supported API, so it is written here as a numeric constant.
const fileWriteEA = 0x10

// appendFileAccess is the access mask of an append-only write handle. It keeps
// FILE_APPEND_DATA so every write lands at the end of the file, and requests the
// rest of the rights GENERIC_WRITE grants a file except FILE_WRITE_DATA,
// matching the access rights os.OpenFile requests for os.O_WRONLY|os.O_APPEND in
// current Go releases.
// Those rights let the public *os.File from NewFileWriter use File.Sync, whose
// FlushFileBuffers call requires write access, and update attributes or
// extended attributes like an os.OpenFile handle. GENERIC_WRITE is not used
// because it can grant FILE_WRITE_DATA, which would add random-access writes and
// change the append-only semantics.
const appendFileAccess = syscall.FILE_APPEND_DATA |
	syscall.FILE_WRITE_ATTRIBUTES |
	fileWriteEA |
	syscall.STANDARD_RIGHTS_WRITE |
	syscall.SYNCHRONIZE

// openLogFile opens path for appending, creating it with fileMode when missing.
//
// Windows has no O_NOFOLLOW, so CreateFile is called with
// FILE_FLAG_OPEN_REPARSE_POINT: the returned handle refers to the final path
// component itself instead of following a symbolic link or a junction/mount
// point reparse point. The handle is then rejected when it is a reparse point,
// so the decision is made on the very handle the writer would use and cannot be
// raced by swapping the path between a check and the open.
//
// The path is opened exactly as the caller passed it, so Win32 keeps translating
// it the way os.OpenFile would (trailing dots and spaces, 8.3 names, "." and
// "..", "/" as a separator). The standard library only prefixes long paths with
// \\?\ on systems where the process cannot use long paths, and since Go marks
// the process long-path aware on Windows 10 1703 and later, that prefix is
// normally not needed. A path the unprefixed call rejects with
// ERROR_FILENAME_EXCED_RANGE is retried once in the extended-length form, but
// only when that conversion cannot change the target: the extended form takes
// trailing dots, trailing spaces and "." literally, so a path that carries them
// is left to fail with the original error.
func openLogFile(path string) (*os.File, error) {
	h, err := createFile(path)
	if err != nil {
		// Only the CreateFile call can be retried. A path that reports another
		// error, for example ERROR_PATH_NOT_FOUND or ERROR_ACCESS_DENIED, keeps
		// that error: it is not a length problem.
		if retryPath, ok := extendedRetryPath(path, err); ok {
			retryHandle, retryErr := createFile(retryPath)
			if retryErr == nil {
				// The extended spelling is only the argument of the successful
				// CreateFile: the handle wraps the caller path, so *os.File.Name()
				// keeps the public form and rotation compares it with its own
				// pathPrefix-derived names.
				return newLogFile(retryHandle, path)
			}
			// The retry is the operation that failed last, so it is the reported
			// cause: the initial length error alone would hide the real failure,
			// for example a permission problem. The error keeps the caller path
			// and the initial error as context, because the retry path is a
			// different spelling that a caller cannot derive from Path.
			return nil, &os.PathError{
				Op:   "open",
				Path: path,
				Err:  fmt.Errorf("%w (retry with %q; initial attempt failed: %v)", retryErr, retryPath, err),
			}
		}
		return nil, err
	}
	return newLogFile(h, path)
}

// createFile is the CreateFile call of openLogFile. It is a variable so tests can
// inject the result of one attempt — for example the length error a system
// without long path support reports — instead of depending on system limits.
//
// The access mode, share mode and creation disposition mirror what os.OpenFile
// derives from fileFlag (O_WRONLY|O_CREATE|O_APPEND), with the append-only
// access mask above. An existing file is opened without touching its
// permissions.
var createFile = func(path string) (syscall.Handle, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return syscall.InvalidHandle, &os.PathError{Op: "open", Path: path, Err: err}
	}

	h, err := syscall.CreateFile(name,
		appendFileAccess, // O_APPEND writes at the end of the file
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE,
		nil,
		syscall.OPEN_ALWAYS, // O_CREATE without O_EXCL/O_TRUNC
		syscall.FILE_ATTRIBUTE_NORMAL|syscall.FILE_FLAG_OPEN_REPARSE_POINT,
		0)
	if err != nil {
		return syscall.InvalidHandle, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return h, nil
}

// newLogFile verifies on h itself that the final path component is not a reparse
// point, then wraps the handle in an *os.File.
//
// A failure here is final: the handle already refers to a concrete file, so
// retrying with another spelling of the path could not change the outcome.
func newLogFile(h syscall.Handle, path string) (*os.File, error) {
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &info); err != nil {
		syscall.CloseHandle(h)
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if info.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		syscall.CloseHandle(h)
		return nil, fmt.Errorf("golog: refusing to open %q as a log file: the final path component is a reparse point", path)
	}
	return os.NewFile(uintptr(h), path), nil
}

// extendedRetryPath returns the extended-length form of path and reports whether
// the failed open should be retried with it.
//
// A retry happens at most once and only when the CreateFile error is exactly
// ERROR_FILENAME_EXCED_RANGE and the conversion cannot change the target: the
// extended form takes trailing dots, trailing spaces and "." literally, so a path
// with such a component is not converted, and device or already extended paths
// are left alone. Any other error, including ERROR_PATH_NOT_FOUND and
// ERROR_ACCESS_DENIED, is not a length problem and fails with the original error.
func extendedRetryPath(path string, err error) (string, bool) {
	if !errors.Is(err, errorFilenameExceededRange) {
		return "", false
	}
	if hasTrailingDotOrSpace(path) {
		return "", false
	}
	extended, ok := extendedPath(path)
	if !ok {
		return "", false
	}
	return extended, true
}

// hasTrailingDotOrSpace reports whether any component of path ends with a dot or
// a space. Win32 strips those from a traditional path, but the extended-length
// form (and the kernel walk behind an already extended path) takes them
// literally, so converting such a path could reach a different file.
func hasTrailingDotOrSpace(path string) bool {
	start := 0
	for i := 0; i <= len(path); i++ {
		if i < len(path) && !isPathSeparator(path[i]) {
			continue
		}
		if i > start {
			last := path[i-1]
			if last == '.' || last == ' ' {
				return true
			}
		}
		start = i + 1
	}
	return false
}

// extendedPath returns the extended-length form of path and reports whether the
// conversion applies. Converting is what keeps a log file above the default 260
// character limit reachable on a system where the process cannot use long paths;
// the result is identical to the form the standard library hands to CreateFile
// there.
//
// The extended form (\\?\C:\... or \\?\UNC\server\share\...) interprets only "\"
// as a separator, so the path is first made absolute with syscall.FullPath. The
// expanded path decides the prefix: a relative path resolved against a working
// directory on a UNC share becomes a UNC path and needs the \\?\UNC\ form. A
// path that is already extended, a device path, or a path below the length
// threshold is returned unchanged with false.
func extendedPath(path string) (string, bool) {
	return extendedPathWithResolver(path, syscall.FullPath)
}

// extendedPathWithResolver resolves path before deciding whether its target is
// long enough for the extended-length form.
func extendedPathWithResolver(path string, resolve func(string) (string, error)) (string, bool) {
	if hasExtendedOrDevicePrefix(path) {
		return path, false
	}
	absolute, err := resolve(path)
	if err != nil {
		return path, false
	}
	if !isLongPath(absolute) {
		return path, false
	}
	return extendedAbsolutePath(absolute)
}

// extendedAbsolutePath returns the extended-length form of an absolute path. A
// path that is already extended or names a device is returned unchanged with
// false: another prefix would change its meaning.
func extendedAbsolutePath(path string) (string, bool) {
	if hasExtendedOrDevicePrefix(path) {
		return path, false
	}
	if len(path) >= 2 && isPathSeparator(path[0]) && isPathSeparator(path[1]) {
		// The \\?\UNC\ prefix replaces the leading \\ of a UNC path.
		return `\\?\UNC\` + path[2:], true
	}
	return `\\?\` + path, true
}

// hasExtendedOrDevicePrefix reports whether path already carries an
// extended-length or device prefix, which must not be prefixed again.
func hasExtendedOrDevicePrefix(path string) bool {
	if len(path) < 4 {
		return false
	}
	if path[:4] == `\??\` {
		return true
	}
	if isPathSeparator(path[0]) && isPathSeparator(path[1]) && path[2] == '?' && isPathSeparator(path[3]) {
		return true
	}
	return isPathSeparator(path[0]) && isPathSeparator(path[1]) && path[2] == '.' && isPathSeparator(path[3])
}

// isLongPath reports whether the resolved path is long enough for the default
// 260 character limit to be the reason an open fails.
func isLongPath(path string) bool {
	return len(path) >= 248
}

// isPathSeparator reports whether c separates path elements on Windows, which
// accepts both '\' and '/'.
func isPathSeparator(c uint8) bool {
	return c == '\\' || c == '/'
}
