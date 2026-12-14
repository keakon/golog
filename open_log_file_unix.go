//go:build unix

package golog

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
)

// finalSymlinkErrno is the errno open(2) reports when O_NOFOLLOW meets a
// symbolic link as the final path component. POSIX specifies ELOOP; FreeBSD
// and DragonFly report EMLINK, and NetBSD reports EFTYPE, which the syscall
// package only exports on some platforms.
var finalSymlinkErrno = func() syscall.Errno {
	switch runtime.GOOS {
	case "freebsd", "dragonfly":
		return syscall.EMLINK
	case "netbsd":
		return syscall.Errno(0x4f) // EFTYPE
	}
	return syscall.ELOOP
}()

// openLogFile opens path for appending, creating it with fileMode when missing.
//
// O_NOFOLLOW makes open(2) reject a symbolic link in the final path component,
// so the check cannot be raced by replacing the path between a stat and the
// open: the kernel either opens the file the path names or fails. A dangling
// link is rejected the same way instead of being created through, and an
// existing file is opened without touching its permissions. Where the final
// link is reported as ELOOP, that errno also covers too many levels of symbolic
// links, whether from a self-loop or an acyclic chain over the platform limit.
// Parent-directory links are still followed within the limit.
func openLogFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, fileFlag|syscall.O_NOFOLLOW, fileMode)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("golog: refusing to open %q as a log file: too many levels of symbolic links or the final component is a symbolic link: %w", path, err)
		}
		if finalSymlinkErrno != syscall.ELOOP && errors.Is(err, finalSymlinkErrno) {
			return nil, fmt.Errorf("golog: refusing to open %q as a log file: the final component is a symbolic link: %w", path, err)
		}
		return nil, err
	}
	return f, nil
}
