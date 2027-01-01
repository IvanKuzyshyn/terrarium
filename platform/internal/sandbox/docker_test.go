package sandbox

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"
)

// The container already exists, as it does when the response to an earlier attempt was lost.
func TestDockerCreate(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	id := uuid.New()
	container := "/" + apiVersion + "/containers/terrarium-sbx-" + id.String()
	var created struct{ HostConfig struct{ ExtraHosts []string } }
	mux := http.NewServeMux()
	mux.HandleFunc("POST /"+apiVersion+"/containers/create", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusConflict)
	})
	mux.HandleFunc("POST "+container+"/start", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	})
	mux.HandleFunc("GET "+container+"/json", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"Id":"c1","State":{"Running":true}}`)) //nolint:errcheck
	})

	// t.TempDir is too long for a socket path on macOS.
	dir, err := os.MkdirTemp("", "docker")
	g.Expect(err).NotTo(HaveOccurred())
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "sock")
	l, err := net.Listen("unix", socket)
	g.Expect(err).NotTo(HaveOccurred())
	srv := httptest.NewUnstartedServer(mux)
	srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)

	sb, err := NewDocker(socket, "net", "test", []string{"gateway:10.0.0.2"}).Create(t.Context(), CreateRequest{RunID: id})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(sb).To(Equal(Sandbox{RunID: id, ContainerID: "c1", Endpoint: "http://terrarium-sbx-" + id.String() + ":7777", Running: true}))
	g.Expect(created.HostConfig.ExtraHosts).To(Equal([]string{"gateway:10.0.0.2"}))
}
