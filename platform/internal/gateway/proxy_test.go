package gateway

import (
	"bytes"
	"crypto/hpke"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/gomega"

	"terrarium/internal/run"
)

// clientHello returns the first thing a TLS client with this config sends.
func clientHello(t *testing.T, cfg *tls.Config) []byte {
	t.Helper()
	client, server := net.Pipe()
	defer server.Close()
	go func() {
		defer client.Close()
		cfg := cfg.Clone()
		cfg.InsecureSkipVerify = cfg.ServerName == ""
		_ = tls.Client(client, cfg).Handshake()
	}()
	var hello []byte
	g := NewWithT(t)
	// Until the handshake message is complete: 4 bytes of header, then the length it states.
	for length := 1; len(hello) == 0 || len(unrecord(hello)) < length; {
		header := make([]byte, 5)
		_, err := io.ReadFull(server, header)
		g.Expect(err).NotTo(HaveOccurred())
		body := make([]byte, binary.BigEndian.Uint16(header[3:]))
		_, err = io.ReadFull(server, body)
		g.Expect(err).NotTo(HaveOccurred())
		hello = append(append(hello, header...), body...)
		msg := unrecord(hello)
		length = 4 + int(binary.BigEndian.Uint32(append([]byte{0}, msg[1:4]...)))
	}
	return hello
}

// unrecord removes the record headers.
func unrecord(records []byte) (msg []byte) {
	for len(records) > 0 {
		end := 5 + int(binary.BigEndian.Uint16(records[3:]))
		msg = append(msg, records[5:end]...)
		records = records[end:]
	}
	return msg
}

// rerecord puts every n bytes of the handshake message into a record of their own.
func rerecord(hello []byte, n int) (records []byte) {
	msg := unrecord(hello)
	for len(msg) > 0 {
		n := min(n, len(msg))
		records = append(records, 22, 3, 1, 0, byte(n))
		records = append(records, msg[:n]...)
		msg = msg[n:]
	}
	return records
}

// echConfigList is what a site publishes for Encrypted Client Hello. publicName is the name that stays readable.
func echConfigList(t *testing.T, publicName string) []byte {
	t.Helper()
	kem, err := hpke.NewKEM(0x0020) // X25519
	NewWithT(t).Expect(err).NotTo(HaveOccurred())
	key, err := kem.GenerateKey()
	NewWithT(t).Expect(err).NotTo(HaveOccurred())
	prefixed := func(b []byte) []byte { return append(binary.BigEndian.AppendUint16(nil, uint16(len(b))), b...) }

	contents := append([]byte{1, 0, 0x20}, prefixed(key.PublicKey().Bytes())...)
	contents = append(contents, 0, 4, 0, 1, 0, 1) // HKDF-SHA256, AES-128-GCM
	contents = append(contents, 0, byte(len(publicName)))
	contents = append(contents, publicName...)
	contents = append(contents, 0, 0)
	return prefixed(append([]byte{0xfe, 0x0d}, prefixed(contents)...))
}

func TestConnectServerName(t *testing.T) {
	named := func(name string) *tls.Config { return &tls.Config{ServerName: name} }
	long := named("example.test")
	for range 100 {
		long.NextProtos = append(long.NextProtos, strings.Repeat("x", 200))
	}
	hello := clientHello(t, named("example.test"))
	trailingDot := bytes.Replace(clientHello(t, named("example.testx")), []byte("testx"), []byte("test."), 1)
	encrypted := func(publicName string) []byte {
		return clientHello(t, &tls.Config{ServerName: "hidden.test", EncryptedClientHelloConfigList: echConfigList(t, publicName)})
	}

	for _, c := range []struct {
		name string
		sent []byte
		// chunk is how many bytes the client sends at a time. 0: all of them.
		chunk      int
		reason     string // empty: allowed
		serverName string
	}{
		{name: "right name", sent: hello},
		{name: "upper case", sent: clientHello(t, named("EXAMPLE.Test"))},
		{name: "split over records", sent: rerecord(hello, 50)},
		{name: "split over packets", sent: hello, chunk: 100},
		{name: "longer than a record", sent: clientHello(t, long)},
		{name: "data after the hello", sent: append(bytes.Clone(hello), "early data"...)},
		// The gateway cannot tell it from the meaningless one that browsers send.
		{name: "encrypted hello", sent: encrypted("example.test")},

		{name: "other name", sent: clientHello(t, named("other.test")), reason: "server_name", serverName: "other.test"},
		{name: "other name split over records", sent: rerecord(clientHello(t, named("other.test")), 50), reason: "server_name", serverName: "other.test"},
		{name: "subdomain", sent: clientHello(t, named("a.example.test")), reason: "server_name", serverName: "a.example.test"},
		{name: "encrypted hello with other public name", sent: encrypted("other.test"), reason: "server_name", serverName: "other.test"},
		{name: "no name", sent: clientHello(t, named("")), reason: "no_server_name"},
		// TLS forbids it, and clients do not send it.
		{name: "trailing dot", sent: trailingDot, reason: "not_tls"},
		{name: "too long", sent: rerecord(clientHello(t, long), 1), reason: "not_tls"},
		{name: "plain HTTP", sent: []byte("GET / HTTP/1.1\r\nHost: example.test\r\n\r\n"), reason: "not_tls"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := NewWithT(t)
			st := newFakeStore()
			e := newEnv(t, st)
			secret, id := st.add(run.HarnessClaude, run.StatusRunning, 1000, 0, "example.test")
			resp, conn, br := connect(t, e.proxy.URL, "CONNECT", "example.test:443", basic(secret), "")
			g.Expect(resp.StatusCode).To(Equal(http.StatusOK))
			conn.SetDeadline(time.Now().Add(5 * time.Second))
			go func() {
				chunk := c.chunk
				if chunk == 0 {
					chunk = len(c.sent)
				}
				for i := 0; i < len(c.sent); i += chunk {
					conn.Write(c.sent[i:min(i+chunk, len(c.sent))])
					if c.chunk != 0 {
						time.Sleep(time.Millisecond)
					}
				}
			}()

			if c.reason == "" {
				got := make([]byte, len(c.sent))
				_, err := io.ReadFull(br, got)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(bytes.Equal(got, c.sent)).To(BeTrue(), "the upstream gets exactly what the client sent")
				g.Expect(st.eventsFor(id)).To(Equal([]map[string]any{{"decision": "allowed", "via": "connect", "host": "example.test:443"}}))
				return
			}
			// An error is fine: the connection is reset if the gateway has not read everything.
			got, _ := io.ReadAll(br)
			want := map[string]any{"decision": "denied", "via": "connect", "host": "example.test:443", "reason": c.reason}
			if c.reason == "not_tls" {
				g.Expect(got).To(BeEmpty())
			} else {
				g.Expect(got).To(Equal([]byte{21, 3, 3, 0, 2, 2, 112}), "TLS alert unrecognized_name")
			}
			if c.serverName != "" {
				want["server_name"] = c.serverName
			}
			g.Expect(st.eventsFor(id)).To(Equal([]map[string]any{want}))
		})
	}
}

// npm opens tunnels that it then does not use. They are no attempt to reach anything.
func TestConnectUnused(t *testing.T) {
	g := NewWithT(t)
	st := newFakeStore()
	e := newEnv(t, st)
	secret, id := st.add(run.HarnessClaude, run.StatusRunning, 1000, 0, "example.test")
	_, conn, br := connect(t, e.proxy.URL, "CONNECT", "example.test:443", basic(secret), "")
	g.Expect(conn.(*net.TCPConn).CloseWrite()).To(Succeed())
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, err := br.ReadByte()
	g.Expect(err).To(Equal(io.EOF), "the gateway closes the connection")
	g.Expect(st.eventsFor(id)).To(BeEmpty())
}

func TestReadServerNameTimeout(t *testing.T) {
	g := NewWithT(t)
	client, server := net.Pipe()
	defer client.Close()
	go client.Write([]byte{22, 3, 1}) //nolint:errcheck
	_, _, err := readServerName(server, server, 50*time.Millisecond)
	g.Expect(err).To(MatchError(ContainSubstring("timeout")))
}

func TestConnectPrivateAddress(t *testing.T) {
	g := NewWithT(t)
	st := newFakeStore()
	e := newEnv(t, st)
	e.gw.Dial = dialPublic
	secret, id := st.add(run.HarnessClaude, run.StatusRunning, 1000, 0, "localhost")
	resp, _, _ := connect(t, e.proxy.URL, "CONNECT", "localhost:443", basic(secret), "")
	g.Expect(resp.StatusCode).To(Equal(http.StatusForbidden))
	g.Expect(st.eventsFor(id)).To(Equal([]map[string]any{{"decision": "denied", "via": "connect", "host": "localhost:443", "reason": "address"}}))

	for addr, want := range map[string]bool{
		"104.16.0.34": true, "2606:4700::1": true,
		"127.0.0.1": false, "::1": false, "0.0.0.0": false, "10.0.0.1": false, "172.31.250.2": false, "192.168.5.2": false,
		"169.254.169.254": false, "::ffff:169.254.169.254": false, "fd00:ec2::254": false, "fe80::1": false, "100.100.100.100": false,
	} {
		g.Expect(isPublic(netip.MustParseAddr(addr))).To(Equal(want), addr)
	}
}
