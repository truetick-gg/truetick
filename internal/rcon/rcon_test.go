package rcon

import (
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

// fakeRCON serves one auth (success) then echoes a canned response per command.
func fakeRCON(t *testing.T, password string, responses map[string]string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		for {
			id, typ, body, err := readPacket(c)
			if err != nil {
				return
			}
			switch typ {
			case 3: // auth
				rid := id
				if body != password {
					rid = -1
				}
				writePacket(c, rid, 2, "")
			case 2: // exec
				writePacket(c, id, 0, responses[body])
			}
		}
	}()
	return ln.Addr().String()
}

// test-local framing helpers (mirror the client's wire format)
func writePacket(w io.Writer, id, typ int32, body string) {
	payload := make([]byte, 0, 10+len(body))
	var hdr [8]byte
	binary.LittleEndian.PutUint32(hdr[0:4], uint32(id))
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(typ))
	payload = append(payload, hdr[:]...)
	payload = append(payload, []byte(body)...)
	payload = append(payload, 0, 0)
	var sz [4]byte
	binary.LittleEndian.PutUint32(sz[:], uint32(len(payload)))
	w.Write(sz[:])
	w.Write(payload)
}
func readPacket(r io.Reader) (id, typ int32, body string, err error) {
	var sz [4]byte
	if _, err = io.ReadFull(r, sz[:]); err != nil {
		return
	}
	n := binary.LittleEndian.Uint32(sz[:])
	buf := make([]byte, n)
	if _, err = io.ReadFull(r, buf); err != nil {
		return
	}
	id = int32(binary.LittleEndian.Uint32(buf[0:4]))
	typ = int32(binary.LittleEndian.Uint32(buf[4:8]))
	body = string(buf[8 : n-2])
	return
}

func TestRCONAuthAndExec(t *testing.T) {
	addr := fakeRCON(t, "secret", map[string]string{"tps": "20.0"})
	c, err := Dial(addr, "secret", time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	out, err := c.Exec("tps")
	if err != nil || out != "20.0" {
		t.Fatalf("exec = %q %v", out, err)
	}
}

func TestRCONAuthFailure(t *testing.T) {
	addr := fakeRCON(t, "secret", nil)
	if _, err := Dial(addr, "wrong", time.Second); err == nil {
		t.Fatal("expected auth failure")
	}
}
