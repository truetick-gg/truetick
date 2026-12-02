package sftp

// dummyHash equalizes verify timing for the unknown/disabled/no-hash cases so an
// attacker cannot distinguish them from a wrong-password-on-enabled-server.
// It is made with the current parameters, so it matches every hash made since
// sec-07 lowered the memory cost; a hash stored before that (64 MiB) verifies
// measurably slower until its server's SFTP password is rotated.
var dummyHash, _ = HashPassword("sftp-timing-equalizer-not-a-real-password")

// NewAuthenticator builds an Authenticator over a per-node spec lookup. lookup
// returns (enabled, passwordHash, ok) for a serverID from the node's spec cache
// (registry.Cache on control, AgentStore on the agent). The result is
// timing-equalized: every call runs exactly one argon2 verify.
func NewAuthenticator(lookup func(serverID string) (enabled bool, passwordHash string, ok bool)) Authenticator {
	return func(serverID, password string) bool {
		enabled, hash, ok := lookup(serverID)
		if !ok || !enabled || hash == "" {
			VerifyPassword(dummyHash, password) // equalize timing; ignore result
			return false
		}
		return VerifyPassword(hash, password)
	}
}
