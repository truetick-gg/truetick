//go:build !windows

package backup

import "net"

// mkSocket creates a unix domain socket at path — the kind a plugin leaves
// under /data and which used to fail the whole snapshot.
func mkSocket(path string) error {
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	return l.Close()
}
