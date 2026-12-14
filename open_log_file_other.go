//go:build !unix && !windows

package golog

import "os"

// openLogFile is the fail-closed variant for the targets that are neither Unix
// nor Windows (for example plan9, js/wasm and wasip1), where this package has
// no way to reject a symbolic link as part of the open itself. Falling back to
// os.OpenFile would either follow a link that may point anywhere or rely on a
// stat before the open, which a local attacker can race; either way the file
// writer could end up appending to an unintended file. The constructors
// therefore surface ErrUnsupportedPlatform unchanged.
func openLogFile(path string) (*os.File, error) {
	return nil, ErrUnsupportedPlatform
}
