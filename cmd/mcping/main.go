// Command mcping exits 0 if the Minecraft server at <host:port> answers a
// status (server-list) ping within the timeout, else exits 1. Used as the
// readiness check in the CRIU restore benchmark.
package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"flag"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"mchost/internal/lifecycle"
	"mchost/internal/protocol"
)

func ping(addr string, timeout time.Duration) bool {
	return lifecycle.NewMCStatusProber(timeout).Ready(context.Background(), addr, false)
}

// status dials addr, performs a status handshake + request and returns the
// raw status JSON — `mcping -json host:port` shows exactly what a client's
// server list receives (description, favicon, sample) without relying on a
// third-party pinger's cache.
func status(addr string, timeout time.Duration) (string, error) {
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	port, _ := strconv.Atoi(portStr)

	var hs bytes.Buffer
	_ = protocol.WriteVarInt(&hs, 0x00)
	_ = protocol.WriteVarInt(&hs, 765)
	_ = protocol.WriteString(&hs, host)
	_ = binary.Write(&hs, binary.BigEndian, uint16(port))
	_ = protocol.WriteVarInt(&hs, 1)
	var frame bytes.Buffer
	_ = protocol.WriteVarInt(&frame, hs.Len())
	frame.Write(hs.Bytes())
	if _, err := conn.Write(frame.Bytes()); err != nil {
		return "", err
	}
	if _, err := conn.Write([]byte{0x01, 0x00}); err != nil { // Status Request
		return "", err
	}
	_, body, err := protocol.ReadPacket(conn)
	if err != nil {
		return "", err
	}
	r := bytes.NewReader(body)
	if id, _, err := protocol.ReadVarInt(r); err != nil || id != 0x00 {
		return "", fmt.Errorf("not a status response (id %d, err %v)", id, err)
	}
	return protocol.ReadString(r)
}

func main() {
	timeout := flag.Duration("timeout", 3*time.Second, "status-ping timeout")
	asJSON := flag.Bool("json", false, "print the status JSON instead of exiting 0/1")
	flag.Parse()
	addr := flag.Arg(0)
	if addr == "" {
		fmt.Fprintln(os.Stderr, "usage: mcping [-timeout d] [-json] <host:port>")
		os.Exit(2)
	}
	if *asJSON {
		js, err := status(addr, *timeout)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(js)
		return
	}
	if ping(addr, *timeout) {
		os.Exit(0)
	}
	os.Exit(1)
}
