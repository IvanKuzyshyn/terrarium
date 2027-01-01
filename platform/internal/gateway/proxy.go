package gateway

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"terrarium/internal/credentials"
	"terrarium/internal/run"
	"terrarium/internal/store"
)

// ProxyHandler serves the CONNECT egress proxy.
func (g *Gateway) ProxyHandler() http.Handler {
	g.init()
	return http.HandlerFunc(g.serveConnect)
}

func (g *Gateway) serveConnect(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	host := truncate(r.Host)
	auth := r.Header.Get("Proxy-Authorization")
	if r.Method != http.MethodConnect {
		slog.Info("egress denied", "reason", "method", "method", r.Method, "host", host)
		if secret, ok := proxySecret(auth); ok {
			if s, err := g.Store.GatewayRunBySecretHash(ctx, credentials.Hash(secret)); err == nil {
				g.denyConnect(ctx, s, host, "method")
			}
		}
		writeError(w, http.StatusForbidden, "only CONNECT is supported")
		return
	}
	if auth == "" {
		w.Header().Set("Proxy-Authenticate", `Basic realm="terrarium"`)
		writeError(w, http.StatusProxyAuthRequired, "proxy authentication required")
		return
	}
	secret, ok := proxySecret(auth)
	if !ok {
		writeError(w, http.StatusForbidden, "missing or unknown credential")
		return
	}
	s, err := g.Store.GatewayRunBySecretHash(ctx, credentials.Hash(secret))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusForbidden, "missing or unknown credential")
		return
	}
	if err != nil {
		slog.Error("run lookup", "err", err)
		writeError(w, http.StatusServiceUnavailable, "run lookup failed")
		return
	}
	if s.Status != run.StatusRunning {
		g.denyConnect(ctx, s, host, "status")
		writeError(w, http.StatusForbidden, "run not active")
		return
	}
	hostname, port, err := net.SplitHostPort(r.Host)
	if err != nil || port != "443" {
		g.denyConnect(ctx, s, host, "port")
		writeError(w, http.StatusForbidden, "host not allowed")
		return
	}
	if !slices.Contains(s.Allow, hostname) {
		g.denyConnect(ctx, s, host, "host")
		writeError(w, http.StatusForbidden, "host not allowed")
		return
	}

	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	upstream, err := g.Dial(dialCtx, "tcp", r.Host)
	cancel()
	if errors.Is(err, errNotPublic) {
		g.denyConnect(ctx, s, host, "address")
		writeError(w, http.StatusForbidden, "host has no public address")
		return
	}
	if err != nil {
		slog.Error("egress dial", "run", s.ID, "host", host, "err", err)
		writeError(w, http.StatusBadGateway, "upstream unreachable")
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		upstream.Close()
		writeError(w, http.StatusInternalServerError, "hijack unsupported")
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	_, _ = client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
	// A CDN serves many sites from one address and picks one by this name, so the allowed host's address
	// alone would also lead to the others.
	name, hello, err := readServerName(client, buf, helloTimeout)
	if err != nil || !strings.EqualFold(name, hostname) {
		// Clients also open tunnels that they then do not use, which is no attempt to reach anything.
		if len(hello) > 0 || errors.Is(err, os.ErrDeadlineExceeded) {
			g.denyServerName(ctx, s, host, name, err)
		}
		if err == nil {
			_, _ = client.Write(alertUnrecognizedName)
		}
		client.Close()
		upstream.Close()
		return
	}
	slog.Info("egress allowed", "run", s.ID, "host", host)
	g.event(ctx, s.ID, map[string]any{"decision": "allowed", "via": "connect", "host": host})
	rest, _ := buf.Reader.Peek(buf.Reader.Buffered())
	_, _ = upstream.Write(append(hello, rest...))
	go pipe(upstream, client)
	pipe(client, upstream)
}

const (
	// The client speaks first in TLS, so this is only for clients that do not use it.
	helloTimeout = 10 * time.Second
	// Post-quantum keys make a ClientHello about 2 KB.
	maxHello = 64 << 10
)

// alertUnrecognizedName is a fatal TLS alert, which clients show as "unrecognized name".
var alertUnrecognizedName = []byte{21, 3, 3, 0, 2, 2, 112}

var errHelloRead = errors.New("ClientHello read")

// readServerName reads the client's ClientHello from r, which wraps client, without answering it. It returns
// the server name, which may be empty, and all that it read.
func readServerName(client net.Conn, r io.Reader, timeout time.Duration) (name string, read []byte, err error) {
	_ = client.SetReadDeadline(time.Now().Add(timeout))
	defer client.SetReadDeadline(time.Time{}) //nolint:errcheck
	c := &helloConn{Conn: client, r: io.LimitReader(r, maxHello)}
	err = tls.Server(c, &tls.Config{GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		name = hello.ServerName
		return nil, errHelloRead
	}}).Handshake()
	if !errors.Is(err, errHelloRead) {
		return "", c.read, err
	}
	return name, c.read, nil
}

// helloConn keeps what is read from it and sends nothing.
type helloConn struct {
	net.Conn
	r    io.Reader
	read []byte
}

func (c *helloConn) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.read = append(c.read, p[:n]...)
	return n, err
}

func (c *helloConn) Write(p []byte) (int, error) { return len(p), nil }

var errNotPublic = errors.New("not a public address")

// dialPublic refuses addresses on the gateway's own networks, which sandboxes must not reach whatever an
// allowed name resolves to.
func dialPublic(ctx context.Context, network, addr string) (net.Conn, error) {
	d := net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		if !isPublic(ap.Addr()) {
			return errNotPublic
		}
		return nil
	}}
	return d.DialContext(ctx, network, addr)
}

// sharedAddresses are private too (RFC 6598). VPNs such as Tailscale use them.
var sharedAddresses = netip.MustParsePrefix("100.64.0.0/10")

func isPublic(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !sharedAddresses.Contains(ip)
}

func (g *Gateway) denyConnect(ctx context.Context, s store.GatewayRun, host, reason string) {
	slog.Info("egress denied", "run", s.ID, "host", host, "reason", reason)
	g.event(ctx, s.ID, map[string]any{"decision": "denied", "via": "connect", "host": host, "reason": reason})
}

// denyServerName records a refused result of readServerName.
func (g *Gateway) denyServerName(ctx context.Context, s store.GatewayRun, host, name string, err error) {
	switch {
	case err != nil:
		slog.Info("no ClientHello", "run", s.ID, "err", err)
		g.denyConnect(ctx, s, host, "not_tls")
	case name == "":
		g.denyConnect(ctx, s, host, "no_server_name")
	default:
		name = truncate(name)
		slog.Info("egress denied", "run", s.ID, "host", host, "reason", "server_name", "server_name", name)
		g.event(ctx, s.ID, map[string]any{"decision": "denied", "via": "connect", "host": host, "reason": "server_name", "server_name": name})
	}
}

// proxySecret extracts the secret from Basic base64("terrarium:<secret>").
func proxySecret(auth string) (string, bool) {
	enc, ok := strings.CutPrefix(auth, "Basic ")
	if !ok {
		return "", false
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(enc))
	if err != nil {
		return "", false
	}
	user, pass, ok := strings.Cut(string(b), ":")
	if !ok || user != credentials.ProxyUser || pass == "" {
		return "", false
	}
	return pass, true
}

func pipe(dst, src net.Conn) {
	defer dst.Close()
	defer src.Close()
	_, _ = io.Copy(dst, src)
}
