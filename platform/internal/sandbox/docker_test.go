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

	"terrarium/internal/run"
)

// fakeDocker serves mux on a unix socket and returns the socket's path.
func fakeDocker(t *testing.T, mux *http.ServeMux) string {
	t.Helper()
	g := NewWithT(t)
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
	return socket
}

// The container already exists, as it does when the response to an earlier attempt was lost.
func TestDockerCreate(t *testing.T) {
	t.Parallel()
	type limits struct {
		PidsLimit int64
		Ulimits   []ulimit
	}
	for runtime, want := range map[string]limits{
		"runc":  {PidsLimit: 100},
		"runsc": {PidsLimit: 800, Ulimits: []ulimit{{Name: "nproc", Soft: 100, Hard: 100}}},
	} {
		t.Run(runtime, func(t *testing.T) {
			t.Parallel()
			g := NewWithT(t)
			id := uuid.New()
			container := "/" + apiVersion + "/containers/terrarium-sbx-" + id.String()
			var created struct {
				HostConfig struct {
					ExtraHosts []string
					limits
				}
			}
			mux := http.NewServeMux()
			mux.HandleFunc("GET /"+apiVersion+"/info", func(w http.ResponseWriter, _ *http.Request) {
				w.Write([]byte(`{"DefaultRuntime":"` + runtime + `"}`)) //nolint:errcheck
			})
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

			sb, err := NewDocker(fakeDocker(t, mux), "net", "test", []string{"gateway:10.0.0.2"}).
				Create(t.Context(), CreateRequest{RunID: id, Resources: run.Resources{PIDs: 100}})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(sb).To(Equal(Sandbox{RunID: id, ContainerID: "c1", Endpoint: "http://terrarium-sbx-" + id.String() + ":7777", Running: true}))
			g.Expect(created.HostConfig.ExtraHosts).To(Equal([]string{"gateway:10.0.0.2"}))
			g.Expect(created.HostConfig.limits).To(Equal(want))
		})
	}
}

func TestDockerCheckNetwork(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status  int
		body    string
		wantErr string
	}{
		"isolated":         {200, `{"Driver":"macvlan","Internal":true,"Options":{}}`, ""},
		"bridge":           {200, `{"Driver":"bridge","Internal":true}`, "could connect to the host"},
		"not internal":     {200, `{"Driver":"macvlan"}`, "could connect to the host"},
		"parent interface": {200, `{"Driver":"macvlan","Internal":true,"Options":{"parent":"eth0"}}`, "could connect to the host"},
		"missing":          {404, `{"message":"network net not found"}`, "network net not found"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := NewWithT(t)
			mux := http.NewServeMux()
			mux.HandleFunc("GET /"+apiVersion+"/networks/net", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				w.Write([]byte(tc.body)) //nolint:errcheck
			})
			err := NewDocker(fakeDocker(t, mux), "net", "test", nil).CheckNetwork(t.Context())
			if tc.wantErr == "" {
				g.Expect(err).NotTo(HaveOccurred())
				return
			}
			g.Expect(err).To(MatchError(ContainSubstring(tc.wantErr)))
		})
	}
}
