package main

import (
	"fmt"
	"log"
	"net"

	"mchost/internal/sftp"
)

// startSFTP starts the per-server SFTP daemon if enabled. lookup resolves a
// server's (sftp_enabled, sftp_password_hash) from the node's spec source
// (registry cache on control, agent store on the agent). Inert when disabled.
func startSFTP(scfg sftpConfig, dataRoot string, lookup func(serverID string) (enabled bool, hash string, ok bool)) error {
	if !scfg.Enabled {
		return nil
	}
	srv, err := sftp.New(sftp.Config{
		HostKeyPath: scfg.HostKeyPath,
		DataRoot:    dataRoot,
		Auth:        sftp.NewAuthenticator(lookup),
	})
	if err != nil {
		return fmt.Errorf("sftp: %w", err)
	}
	ln, err := net.Listen("tcp", scfg.Listen)
	if err != nil {
		return fmt.Errorf("sftp listen %s: %w", scfg.Listen, err)
	}
	log.Printf("sftp: listening on %s", ln.Addr())
	go func() {
		if err := srv.Serve(ln); err != nil {
			log.Printf("sftp: serve: %v", err)
		}
	}()
	return nil
}
