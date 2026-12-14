//go:build unix || windows

package log

// fileWriterSupported reports whether this GOOS has a real openLogFile
// implementation. Every GOOS that satisfies the unix build tag, including
// Android and iOS, uses the Unix implementation.
const fileWriterSupported = true
