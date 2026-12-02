package main

import (
	"bytes"
	"flag"
	"io"
	"log"
	"net"
	"sync"
	"time"

	"mchost/internal/metrics"
	"mchost/internal/protocol"
)

func loginHandshake(host string) []byte {
	var body bytes.Buffer
	_ = protocol.WriteVarInt(&body, 0x00)
	_ = protocol.WriteVarInt(&body, 765)
	_ = protocol.WriteVarInt(&body, len(host))
	body.WriteString(host)
	body.Write([]byte{0x63, 0xDD}) // port 25565
	_ = protocol.WriteVarInt(&body, 2) // login next-state
	var pkt bytes.Buffer
	_ = protocol.WriteVarInt(&pkt, body.Len())
	pkt.Write(body.Bytes())
	return pkt.Bytes()
}

// loginStart encodes a Login Start packet so an offline-mode backend replies
// (Login Success / Set Compression) — bytes back == join path reached the server.
func loginStart(name string) []byte {
	var body bytes.Buffer
	_ = protocol.WriteVarInt(&body, 0x00) // Login Start id
	_ = protocol.WriteVarInt(&body, len(name))
	body.WriteString(name)
	body.Write(make([]byte, 16)) // player UUID (zeros)
	var pkt bytes.Buffer
	_ = protocol.WriteVarInt(&pkt, body.Len())
	pkt.Write(body.Bytes())
	return pkt.Bytes()
}

func main() {
	target := flag.String("target", "127.0.0.1:25565", "proxy address")
	host := flag.String("host", "play.localtest.me", "server hostname")
	n := flag.Int("n", 20, "number of sequential connects")
	flag.Parse()

	rec := metrics.New()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < *n; i++ {
			start := time.Now()
			c, err := net.DialTimeout("tcp", *target, 35*time.Second)
			if err != nil {
				rec.RecordWake(*host, 0, metrics.OutcomeStartFail)
				continue
			}
			_, _ = c.Write(loginHandshake(*host))
			_, _ = c.Write(loginStart("probe"))
			// First byte back == backend reachable through proxy == joined-path open.
			_ = c.SetReadDeadline(time.Now().Add(35 * time.Second))
			buf := make([]byte, 1)
			if _, err := io.ReadFull(c, buf); err != nil {
				rec.RecordWake(*host, 0, metrics.OutcomeClientTimeout)
			} else {
				rec.RecordWake(*host, time.Since(start), metrics.OutcomeJoined)
			}
			_ = c.Close()
			time.Sleep(time.Second) // let server idle-hibernate between runs if timeout is low
		}
	}()
	wg.Wait()

	p50, p95 := rec.Percentiles()
	log.Printf("success=%.0f%%  p50=%v  p95=%v", rec.SuccessRate()*100, p50, p95)
}
