package sftp

import (
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"mchost/internal/files"
)

// Authenticator reports whether password is valid for serverID (the SFTP
// username). Ф5b injects an implementation backed by the node's spec cache.
type Authenticator func(serverID, password string) bool

// Config configures the SFTP daemon. DataRoot is the host dir whose <serverID>
// subdirs are the per-server jails (same dataRoot the file API uses).
type Config struct {
	Addr        string // optional; informational (caller passes the listener to Serve)
	HostKeyPath string
	DataRoot    string
	Auth        Authenticator

	AuthFailMax          int           // per-IP auth failures before block (default 5)
	AuthFailWindow       time.Duration // window for AuthFailMax (default 10m)
	MaxSessionsPerServer int           // concurrent SFTP sessions per server (default 3)
	HandshakeTimeout     time.Duration // SSH handshake read deadline (default 15s)
	MaxConcurrentAuth    int           // password checks in flight, node-wide (default 4)
	MaxPreauthPerIP      int           // not-yet-authenticated connections per IP (default 3)
}

// Server is a per-server-jailed SFTP daemon.
type Server struct {
	cfg              Config
	sshConf          *ssh.ServerConfig // host key + limits; handleConn adds the PasswordCallback per connection
	lnMu             sync.RWMutex
	ln               net.Listener
	lnReady          chan struct{} // closed once ln is set by Serve
	limiter          *failLimiter
	cap              *sessionCap
	checks           checkSlots  // password checks in flight, node-wide
	preauth          *sessionCap // not-yet-authenticated connections per IP
	handshakeTimeout time.Duration
}

// errAuthFailed is the one answer to every refused password attempt: unknown
// user, disabled SFTP, wrong password, spent budget and busy check slots all
// look the same to the client.
var errAuthFailed = errors.New("authentication failed")

// New loads/creates the host key and returns a Server. It does not listen.
func New(cfg Config) (*Server, error) {
	if cfg.Auth == nil || cfg.DataRoot == "" || cfg.HostKeyPath == "" {
		return nil, errors.New("sftp: Auth, DataRoot and HostKeyPath are required")
	}
	signer, err := LoadOrCreateHostKey(cfg.HostKeyPath)
	if err != nil {
		return nil, err
	}
	sc := &ssh.ServerConfig{}
	sc.AddHostKey(signer)
	if cfg.AuthFailMax == 0 {
		cfg.AuthFailMax = 5
	}
	if cfg.AuthFailWindow == 0 {
		cfg.AuthFailWindow = 10 * time.Minute
	}
	if cfg.MaxSessionsPerServer == 0 {
		cfg.MaxSessionsPerServer = 3
	}
	if cfg.HandshakeTimeout == 0 {
		cfg.HandshakeTimeout = 15 * time.Second
	}
	if cfg.MaxConcurrentAuth <= 0 {
		cfg.MaxConcurrentAuth = 4
	}
	if cfg.MaxPreauthPerIP <= 0 {
		cfg.MaxPreauthPerIP = 3
	}
	sc.MaxAuthTries = 3
	return &Server{
		cfg:              cfg,
		sshConf:          sc,
		lnReady:          make(chan struct{}),
		limiter:          newFailLimiter(cfg.AuthFailMax, cfg.AuthFailWindow),
		cap:              newSessionCap(cfg.MaxSessionsPerServer),
		checks:           newCheckSlots(cfg.MaxConcurrentAuth),
		preauth:          newSessionCap(cfg.MaxPreauthPerIP),
		handshakeTimeout: cfg.HandshakeTimeout,
	}, nil
}

// Serve accepts connections on ln until it is closed. Blocks.
func (s *Server) Serve(ln net.Listener) error {
	s.lnMu.Lock()
	s.ln = ln
	s.lnMu.Unlock()
	close(s.lnReady) // signal Addr() waiters
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err // listener closed
		}
		go s.handleConn(conn)
	}
}

// Addr returns the bound listener address. If Serve has not yet started, Addr
// blocks briefly (up to 5 ms) waiting for the listener to be registered, then
// falls back to cfg.Addr.
func (s *Server) Addr() string {
	// Fast path: already set.
	s.lnMu.RLock()
	ln := s.ln
	s.lnMu.RUnlock()
	if ln != nil {
		return ln.Addr().String()
	}
	// Slow path: wait for Serve to register the listener.
	select {
	case <-s.lnReady:
	case <-time.After(5 * time.Millisecond):
		return s.cfg.Addr
	}
	s.lnMu.RLock()
	ln = s.ln
	s.lnMu.RUnlock()
	if ln == nil {
		return s.cfg.Addr
	}
	return ln.Addr().String()
}

func (s *Server) handleConn(nConn net.Conn) {
	defer nConn.Close()
	ip := hostOf(nConn.RemoteAddr())
	if !s.limiter.allow(ip) {
		return // too many recent failures from this IP
	}
	// Connections that have not authenticated yet are capped per address: each
	// can run password checks, and nothing else stopped one address from
	// holding hundreds of them at once (sec-07). One over the cap is closed
	// before the SSH banner, uncharged; the slot frees when its handshake ends.
	if !s.preauth.acquire(ip) {
		return
	}
	var offered atomic.Bool // this connection reached the password check
	conf := *s.sshConf      // NewServerConn copies its config per connection too
	conf.PasswordCallback = func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
		offered.Store(true)
		return s.checkPassword(ip, c.User(), pass)
	}
	_ = nConn.SetReadDeadline(time.Now().Add(s.handshakeTimeout))
	sconn, chans, reqs, err := ssh.NewServerConn(nConn, &conf)
	s.preauth.release(ip) // authenticated or failed: no longer pre-auth
	if err != nil {
		// Password attempts were charged one by one as they failed. A handshake
		// that never offered one (a scan, a timeout, a client that gave up)
		// counts once, as every failed handshake did before.
		if !offered.Load() {
			s.limiter.fail(ip)
		}
		return
	}
	_ = nConn.SetReadDeadline(time.Time{}) // clear deadline after handshake
	defer sconn.Close()
	go ssh.DiscardRequests(reqs)

	user := sconn.User() // validated server id
	for newCh := range chans {
		if newCh.ChannelType() != "session" {
			_ = newCh.Reject(ssh.UnknownChannelType, "only session channels")
			continue
		}
		ch, chReqs, err := newCh.Accept()
		if err != nil {
			continue
		}
		go s.handleSession(user, ch, chReqs)
	}
}

func (s *Server) handleSession(user string, ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer ch.Close()
	for req := range reqs {
		// Only the "sftp" subsystem is supported.
		ok := req.Type == "subsystem" && len(req.Payload) >= 4 && string(req.Payload[4:]) == "sftp"
		_ = req.Reply(ok, nil)
		if !ok {
			continue
		}
		s.serveSFTP(user, ch)
		return
	}
}

// checkPassword decides one password attempt from ip. Every refusal is the
// same errAuthFailed, so the client cannot tell which gate refused it.
//
// A check is one argon2id verify (cred.go) — for unknown users too, against
// dummyHash — run before the connection has proven anything, in the process
// that also runs the wake proxy, metering and provisioning (sec-07). So:
//   - an address whose failure budget is spent gets no verify, even on a
//     connection admitted while it still had budget;
//   - at most cfg.MaxConcurrentAuth verifies run node-wide; an attempt over
//     the cap is refused at once, never queued, and not charged: it checked
//     no password, and busy slots must not lock real users out;
//   - every attempt that is checked and fails is charged to ip as it fails,
//     not once per connection after the handshake.
func (s *Server) checkPassword(ip, user string, pass []byte) (*ssh.Permissions, error) {
	if !s.limiter.allow(ip) {
		return nil, errAuthFailed
	}
	if files.ValidateServerID(user) != nil {
		s.limiter.fail(ip)
		return nil, errAuthFailed
	}
	if !s.checks.tryAcquire() {
		return nil, errAuthFailed
	}
	ok := func() bool {
		defer s.checks.release()
		return s.cfg.Auth(user, string(pass))
	}()
	if !ok {
		s.limiter.fail(ip)
		return nil, errAuthFailed
	}
	return &ssh.Permissions{}, nil
}

// hostOf strips the port from a net.Addr, returning the host/IP.
func hostOf(a net.Addr) string {
	if h, _, err := net.SplitHostPort(a.String()); err == nil {
		return h
	}
	return a.String()
}

func (s *Server) serveSFTP(user string, rw io.ReadWriteCloser) {
	if !s.cap.acquire(user) {
		log.Printf("sftp: session cap reached for %s", user)
		return
	}
	defer s.cap.release(user)
	root, err := os.OpenRoot(filepath.Join(s.cfg.DataRoot, user))
	if err != nil {
		log.Printf("sftp: open jail for %s: %v", user, err)
		return
	}
	defer root.Close()
	srv := sftp.NewRequestServer(rw, newHandlers(root))
	if err := srv.Serve(); err != nil && err != io.EOF {
		log.Printf("sftp: serve %s: %v", user, err)
	}
}
