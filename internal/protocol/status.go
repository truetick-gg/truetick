package protocol

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
)

// Status is the synthetic server-list response the edge answers for a server
// that is not running.
type Status struct {
	Description string // a "\n" starts the second line
	Protocol    int    // echoed from the client's handshake
	MaxPlayers  int
	FaviconPNG  []byte   // 64×64 PNG; the favicon key is omitted when empty
	Sample      []string // player-count tooltip lines; omitted when empty
}

// zeroUUID ids the synthetic sample entries: they are text lines, not players.
const zeroUUID = "00000000-0000-0000-0000-000000000000"

// WriteStatus writes a Status Response packet (id 0x00). s.Protocol is echoed
// from the client's handshake so every client version sees a compatible
// (green) ping instead of the red "Incompatible version!" cross a fixed
// number would cause.
func WriteStatus(w io.Writer, s Status) error {
	players := map[string]any{"max": s.MaxPlayers, "online": 0}
	if len(s.Sample) > 0 {
		sample := make([]map[string]string, 0, len(s.Sample))
		for _, name := range s.Sample {
			sample = append(sample, map[string]string{"name": name, "id": zeroUUID})
		}
		players["sample"] = sample
	}
	status := map[string]any{
		"version":     map[string]any{"name": "mchost", "protocol": s.Protocol},
		"players":     players,
		"description": map[string]any{"text": s.Description},
	}
	if len(s.FaviconPNG) > 0 {
		status["favicon"] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(s.FaviconPNG)
	}
	js, err := json.Marshal(status)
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

// WriteStatusResponse writes a status with just a description — the shape
// readiness probes and test fakes need.
func WriteStatusResponse(w io.Writer, motd string, protocol, maxPlayers int) error {
	return WriteStatus(w, Status{Description: motd, Protocol: protocol, MaxPlayers: maxPlayers})
}
