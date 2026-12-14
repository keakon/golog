//go:build !unix && !windows

package log

// fileWriterSupported reports whether this GOOS has a real openLogFile
// implementation. This build uses the fail-closed open_log_file_other.go.
const fileWriterSupported = false
