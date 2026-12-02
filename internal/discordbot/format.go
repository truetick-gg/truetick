package discordbot

import (
	"fmt"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// usd formats µ$ as a human dollar string with a sub-cent floor.
func usd(micros int64) string {
	return fmt.Sprintf("$%.2f", float64(micros)/1_000_000)
}

// mapError turns a gRPC error into a friendly one-liner. FailedPrecondition
// surfaces the API's own message (e.g. the balance gate wording).
func mapError(err error) string {
	if err == nil {
		return ""
	}
	st, _ := status.FromError(err)
	switch st.Code() {
	case codes.ResourceExhausted:
		return "No free capacity right now. Try again shortly."
	case codes.NotFound:
		return "Server not found (or not yours)."
	case codes.FailedPrecondition:
		if st.Message() != "" {
			return st.Message()
		}
		return "Can't do that in the server's current state."
	default:
		return "Something went wrong. Try again in a moment."
	}
}

// mapWhitelistError maps a /whitelist UpdateWhitelist error to a friendly
// ephemeral one-liner. FailedPrecondition covers two distinct control-plane
// conditions that must NOT collapse into the same copy:
//   - guildOpBinding's broken/stale-binding rejection (internal/api/
//     discordguild.go) — the Discord link itself needs re-setup; the server
//     may well be awake.
//   - UpdateWhitelist's own "server not running" check — the server is
//     asleep; nothing wrong with the binding.
//
// Showing the "sleeping" copy for a broken binding (or vice versa) would be
// dishonest, so the two are distinguished by the CP's own message text.
func mapWhitelistError(err error) string {
	st, _ := status.FromError(err)
	switch st.Code() {
	case codes.InvalidArgument:
		return "That doesn't look like a Minecraft nickname."
	case codes.FailedPrecondition:
		if strings.Contains(st.Message(), "sleeping") {
			return "Server is sleeping. The whitelist works while it's awake."
		}
		return "This server's Discord link needs re-setup. Ask an admin to run /setup."
	default:
		return mapError(err)
	}
}
