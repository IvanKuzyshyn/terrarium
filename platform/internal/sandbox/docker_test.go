package sandbox

import (
	"encoding/json"
	"fmt"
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
					Runtime    string
					ExtraHosts []string
					limits
				}
			}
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
				w.Write([]byte(`{"Id":"c1","State":{"Running":true},"HostConfig":{"Runtime":"earlier"}}`)) //nolint:errcheck
			})

			sb, err := NewDocker(fakeDocker(t, mux), "net", "test", runtime, []string{"gateway:10.0.0.2"}).
				Create(t.Context(), CreateRequest{RunID: id, Resources: run.Resources{PIDs: 100}})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(sb).To(Equal(Sandbox{RunID: id, ContainerID: "c1", Endpoint: "http://terrarium-sbx-" + id.String() + ":7777", Running: true, Runtime: "earlier"}),
				"the runtime of the existing container")
			g.Expect(created.HostConfig.Runtime).To(Equal(runtime))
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
			err := NewDocker(fakeDocker(t, mux), "net", "test", "runsc", nil).CheckNetwork(t.Context())
			if tc.wantErr == "" {
				g.Expect(err).NotTo(HaveOccurred())
				return
			}
			g.Expect(err).To(MatchError(ContainSubstring(tc.wantErr)))
		})
	}
}

func TestParseRuntime(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	g.Expect(ParseRuntime("runsc")).To(Equal("runsc"))
	g.Expect(ParseRuntime("unsafe-runc")).To(Equal("runc"))
	for _, setting := range []string{"", "runc", "unsafe", "RUNSC", "unsafe-runsc", "kata"} {
		_, err := ParseRuntime(setting)
		g.Expect(err).To(MatchError(ContainSubstring("'"+setting+"', but must be")), setting)
	}
}

func TestDockerCheckRuntime(t *testing.T) {
	t.Parallel()
	const features = `{"runsc":{"path":"/usr/bin/runsc","status":{"org.opencontainers.runtime-spec.features":"{\"potentiallyUnsafeConfigAnnotations\":[\"%s\"]}"}}}`
	for name, tc := range map[string]struct {
		runtime  string
		status   int
		runtimes string
		wantErr  string
	}{
		"gVisor":                 {"runsc", 200, fmt.Sprintf(features, "dev.gvisor.flag.debug"), ""},
		"missing":                {"runsc", 200, `{"runc":{"path":"runc"}}`, "gVisor is missing"},
		"another program":        {"runsc", 200, fmt.Sprintf(features, "org.systemd.property."), "does not identify itself as gVisor"},
		"says nothing of itself": {"runsc", 200, `{"runsc":{"path":"/usr/bin/runsc"}}`, "does not identify itself as gVisor"},
		"docker fails":           {"runsc", 500, `{}`, "docker info"},
		"unsafe setting":         {"runc", 200, `{"runc":{"path":"runc"}}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := NewWithT(t)
			mux := http.NewServeMux()
			mux.HandleFunc("GET /"+apiVersion+"/info", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				w.Write([]byte(`{"DefaultRuntime":"runsc","Runtimes":` + tc.runtimes + `}`)) //nolint:errcheck
			})
			err := NewDocker(fakeDocker(t, mux), "net", "test", tc.runtime, nil).CheckRuntime(t.Context())
			if tc.wantErr == "" {
				g.Expect(err).NotTo(HaveOccurred())
				return
			}
			g.Expect(err).To(MatchError(ContainSubstring(tc.wantErr)))
			if tc.status == http.StatusOK {
				g.Expect(err).To(MatchError(And(ContainSubstring("install gVisor (https://"), ContainSubstring("TERRARIUM_SANDBOX_RUNTIME=unsafe-runc"))))
			}
		})
	}
}
