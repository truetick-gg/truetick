package protocol

import (
	"bytes"
	"encoding/json"
	"io"
)

// WriteLoginDisconnect writes a login-state Disconnect packet (id 0x00) carrying a
// JSON chat component as the kick reason, so a player whose wake-on-join failed
// sees a human-readable message instead of a bare closed socket. Framing mirrors
// WriteStatusResponse (status.go). Best-effort: some non-vanilla clients may not
// render it, but the connection still closes cleanly.
func WriteLoginDisconnect(w io.Writer, reason string) error {
	js, err := json.Marshal(map[string]any{"text": reason})
	if err != nil {
		return err
	}
	var body bytes.Buffer
	_ = WriteVarInt(&body, 0x00)
	_ = WriteVarInt(&body, len(js))
	body.Write(js)

	var pkt bytes.Buffer
	_ = WriteVarInt(&pkt, body.Len())
	pkt.Write(body.Bytes())
	_, err = w.Write(pkt.Bytes())
	return err
}
