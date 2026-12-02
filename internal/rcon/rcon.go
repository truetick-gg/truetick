// Package rcon is a minimal Source RCON client (auth + single-packet commands).
package rcon

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"time"
)

const (
	typeExec = 2 // SERVERDATA_EXECCOMMAND
	typeAuth = 3 // SERVERDATA_AUTH
)

// ErrAuthFailed is returned by Dial when the server REJECTS the password (it
// answers the auth packet with id -1). It is distinct from every transport
// error, which is what lets DialServer fall back to the legacy password only
// when the server actually said "wrong password".
var ErrAuthFailed = errors.New("rcon: auth failed")

type Conn struct {
	c       net.Conn
	timeout time.Duration
}

// Dial connects and authenticates. Returns ErrAuthFailed if the password is
// rejected.
func Dial(addr, password string, timeout time.Duration) (*Conn, error) {
	nc, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return nil, err
	}
	c := &Conn{c: nc, timeout: timeout}
	if err := c.send(1, typeAuth, password); err != nil {
		c.Close()
		return nil, err
	}
	id, _, _, err := c.read()
	if err != nil {
		c.Close()
		return nil, err
	}
	if id == -1 {
		c.Close()
		return nil, ErrAuthFailed
	}
	return c, nil
}

// Exec runs a command and returns the response body.
func (c *Conn) Exec(cmd string) (string, error) {
	if err := c.send(2, typeExec, cmd); err != nil {
		return "", err
	}
	_, _, body, err := c.read()
	return body, err
}

func (c *Conn) Close() error { return c.c.Close() }

func (c *Conn) send(id, typ int32, body string) error {
	_ = c.c.SetWriteDeadline(time.Now().Add(c.timeout))
	var payload bytes.Buffer
	binary.Write(&payload, binary.LittleEndian, id)
	binary.Write(&payload, binary.LittleEndian, typ)
	payload.WriteString(body)
	payload.Write([]byte{0, 0})
	var frame bytes.Buffer
	binary.Write(&frame, binary.LittleEndian, int32(payload.Len()))
	frame.Write(payload.Bytes())
	_, err := c.c.Write(frame.Bytes())
	return err
}

func (c *Conn) read() (id, typ int32, body string, err error) {
	_ = c.c.SetReadDeadline(time.Now().Add(c.timeout))
	var size int32
	if err = binary.Read(c.c, binary.LittleEndian, &size); err != nil {
		return
	}
	if size < 10 || size > 65536 {
		err = errors.New("rcon: bad packet size")
		return
	}
	buf := make([]byte, size)
	if _, err = io.ReadFull(c.c, buf); err != nil {
		return
	}
	id = int32(binary.LittleEndian.Uint32(buf[0:4]))
	typ = int32(binary.LittleEndian.Uint32(buf[4:8]))
	body = string(buf[8 : size-2]) // strip trailing two NUL bytes
	return
}
