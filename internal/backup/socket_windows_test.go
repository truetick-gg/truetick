//go:build windows

package backup

import "errors"

// mkSocket is unavailable on Windows; the caller skips.
func mkSocket(string) error { return errors.New("unix sockets unavailable on windows") }
