//go:build isolation

package isolation

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

const (
	hostPort     = 18080
	metadataAddr = "169.254.169.254"
)

// The same binary is the thing sandboxes must not reach: `isolation.test host` in the host's network
// namespace.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "host" {
		if err := serveHost(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

// serveHost listens on every address of the host, TCP and UDP, and reports over HTTP which addresses
// those are and which datagrams arrived.
func serveHost() (err error) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	undo, err := exposeHost()
	defer undo()
	if err != nil {
		return err
	}

	udp, err := net.ListenUDP("udp4", &net.UDPAddr{Port: hostPort})
	if err != nil {
		return err
	}
	var mu sync.Mutex
	received := []string{}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, _, err := udp.ReadFromUDP(buf)
			if err != nil {
				return
			}
			mu.Lock()
			received = append(received, string(buf[:n]))
			mu.Unlock()
		}
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /addresses", func(w http.ResponseWriter, _ *http.Request) {
		addrs, err := hostAddresses()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		json.NewEncoder(w).Encode(addrs) //nolint:errcheck
	})
	mux.HandleFunc("GET /received", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		json.NewEncoder(w).Encode(received) //nolint:errcheck
	})
	srv := &http.Server{Addr: fmt.Sprintf("0.0.0.0:%d", hostPort), Handler: mux}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	select {
	case <-ctx.Done():
		return nil
	case err := <-errc:
		return err
	}
}

// exposeHost gives the host the metadata address, which nothing serves outside a cloud, and turns off
// reverse path filtering, which could hide a UDP path to the host. undo restores both.
func exposeHost() (undo func(), err error) {
	var undos []func()
	undo = func() {
		for _, u := range undos {
			u()
		}
	}
	// The effective value is the highest of `all` and the interface's own.
	files, err := filepath.Glob("/proc/sys/net/ipv4/conf/*/rp_filter")
	if err != nil {
		return undo, err
	}
	for _, f := range files {
		old, err := os.ReadFile(f)
		if err != nil {
			return undo, err
		}
		if err := os.WriteFile(f, []byte("0"), 0); err != nil {
			return undo, err
		}
		undos = append(undos, func() { os.WriteFile(f, old, 0) }) //nolint:errcheck
	}
	if out, err := exec.Command("ip", "address", "add", metadataAddr+"/32", "dev", "lo").CombinedOutput(); err != nil {
		return undo, fmt.Errorf("add the metadata address: %w: %s", err, out)
	}
	undos = append(undos, func() { exec.Command("ip", "address", "del", metadataAddr+"/32", "dev", "lo").Run() }) //nolint:errcheck
	return undo, nil
}

// hostAddresses returns the host's IPv4 addresses, those on Docker's bridges included.
func hostAddresses() ([]string, error) {
	all, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, a := range all {
		ip, _, _ := strings.Cut(a.String(), "/")
		if p := net.ParseIP(ip); p.To4() != nil && !p.IsLoopback() {
			out = append(out, ip)
		}
	}
	return out, nil
}
