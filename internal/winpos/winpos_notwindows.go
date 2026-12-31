//go:build !windows

package winpos

import (
	"errors"

	"waveloggate/internal/config"
)

var errUnsupported = errors.New("window placement is only supported on Windows")

// Get is not implemented on non-Windows platforms.
func Get() (*config.WindowPlacement, error) {
	return nil, errUnsupported
}

// Set is not implemented on non-Windows platforms.
func Set(_ config.WindowPlacement) error {
	return errUnsupported
}
