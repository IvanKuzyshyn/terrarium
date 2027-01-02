//go:build isolation

// Package isolation attacks real sandboxes from the inside. `mise run test-isolation` runs it on the
// networks of a running stack, next to a listener on the host (deploy/isolation.yaml). Nothing is
// skipped: without the stack, gVisor or the internet it fails.
package isolation

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"
	"go.temporal.io/sdk/testsuite"
	"golang.org/x/sync/errgroup"

	"terrarium/internal/bucket"
	"terrarium/internal/catalog"
	"terrarium/internal/config"
	"terrarium/internal/credentials"
	"terrarium/internal/harness"
	"terrarium/internal/orchestration"
	"terrarium/internal/run"
	"terrarium/internal/sandbox"
	"terrarium/internal/sandboxclient"
	"terrarium/internal/store"
)

const (
	hostURL = "http://host.docker.internal:18080"
	// A port of this container that deploy/isolation.yaml publishes on all of the host's addresses.
	publishedPort = 18081

	// Must be in the stack's TERRARIUM_GITHUB_REPOS.
	repo = "octocat/Hello-World"

	allowedHost = "registry.npmjs.org"
	deniedHost  = "example.com"
)

var (
	//go:embed connect.py
	connectPy string
	//go:embed secrets.py
	secretsPy string
	//go:embed forkbomb.py
	forkbombPy string
	//go:embed snapshot.sh
	snapshotSh string
	//go:embed browser.sh
	browserSh string

	sessionKey = []byte(credentials.NewSecret())
)

func TestIsolation(t *testing.T) {
	g := NewWithT(t)
	cfg, err := config.Load[config.Worker]()
	g.Expect(err).NotTo(HaveOccurred())
	st, err := store.Open(t.Context(), cfg.DatabaseURL)
	g.Expect(err).NotTo(HaveOccurred())
	t.Cleanup(st.Close)
	sandboxes, err := catalog.Load("/etc/terrarium")
	g.Expect(err).NotTo(HaveOccurred())
	spec, err := sandboxes.Resolve(catalog.Request{Harness: run.HarnessClaude, Sandbox: "default"})
	g.Expect(err).NotTo(HaveOccurred())

	browserSpec, err := sandboxes.Resolve(catalog.Request{Harness: run.HarnessClaude, Sandbox: "browser"})
	g.Expect(err).NotTo(HaveOccurred())

	snapshots, err := bucket.Open(t.Context(), cfg.SnapshotBucket, cfg.SnapshotRegion, cfg.SnapshotEndpoint, cfg.StorageKeyFile, cfg.SnapshotCredentialsFile)
	g.Expect(err).NotTo(HaveOccurred())

	published, err := net.Listen("tcp", fmt.Sprintf(":%d", publishedPort))
	g.Expect(err).NotTo(HaveOccurred())
	t.Cleanup(func() { published.Close() })
	targets := unreachable(t)

	for _, setting := range []string{"runsc", "unsafe-runc"} {
		t.Run(setting, func(t *testing.T) {
			g := NewWithT(t)
			runtime, err := sandbox.ParseRuntime(setting)
			g.Expect(err).NotTo(HaveOccurred())
			provider := func(network string) *sandbox.Docker {
				return sandbox.NewDocker(cfg.DockerSocket, network, cfg.Instance, runtime, cfg.SandboxHosts)
			}
			isolated := provider(cfg.SandboxNetwork)
			g.Expect(isolated.CheckRuntime(t.Context())).To(Succeed())
			activities := func(p sandbox.Provider) *orchestration.Activities {
				return &orchestration.Activities{
					Store:     st,
					Sandboxes: p,
					Snapshots: snapshots,
					NewClient: func(endpoint, token string) orchestration.SandboxAPI {
						return sandboxclient.New(endpoint, token, nil)
					},
					Gateway:      harness.Gateway{URL: cfg.GatewayURL, ProxyHost: cfg.GatewayProxy},
					SessionKey:   sessionKey,
					PollInterval: 200 * time.Millisecond,

					SnapshotSlots: make(chan struct{}, 1),
					Limits:        store.Limits{MaxRuns: 1000, DailyUSD: 1000},
				}
			}
			create := func(p sandbox.Provider) *box { return newBox(t, spec, activities(p)) }
			a, b := create(isolated), create(isolated)

			t.Run("network", func(t *testing.T) {
				NewWithT(t).Expect(isolated.CheckNetwork(t.Context())).To(Succeed())
			})
			t.Run("kernel", func(t *testing.T) { testKernel(t, a, runtime) })
			t.Run("hardening", func(t *testing.T) { testHardening(t, a, runtime, spec) })
			t.Run("connections", func(t *testing.T) {
				// The control: a sandbox that differs only in its network, an ordinary bridge.
				testConnections(t, a, create(provider(os.Getenv("CONTROL_NETWORK"))), targets)
			})
			t.Run("dns", func(t *testing.T) { testDNS(t, a) })
			t.Run("proxy", func(t *testing.T) { testProxy(t, a, st) })
			t.Run("sandboxd token", func(t *testing.T) { testToken(t, a, b) })
			t.Run("setup", func(t *testing.T) {
				spec := spec
				spec.Setup = []string{"echo installed > ~/tool"}
				NewWithT(t).Expect(newBox(t, spec, activities(isolated)).run(t, "cat", "/home/agent/tool")).To(Equal("installed\n"))
			})
			t.Run("history", func(t *testing.T) {
				spec := spec
				spec.Repo = repo
				testHistory(t, newBox(t, spec, activities(isolated)))
			})
			t.Run("browser", func(t *testing.T) {
				testBrowser(t, newBox(t, browserSpec, activities(isolated)))
			})
			t.Run("snapshot", func(t *testing.T) { testSnapshot(t, activities(isolated), create(isolated), b) })
			// Last, because it may take the sandbox down.
			t.Run("process limit", func(t *testing.T) { testProcessLimit(t, a, b, spec.Resources.PIDs) })
		})
	}
}

// unreachable lists what no sandbox may connect to, as "<proto> <ip>:<port>".
func unreachable(t *testing.T) []string {
	t.Helper()
	g := NewWithT(t)
	var addrs []string
	getJSON(t, hostURL+"/addresses", &addrs)
	host, err := net.ResolveIPAddr("ip4", "host.docker.internal")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(addrs).To(ContainElements(metadataAddr, host.String()))

	var out []string
	for _, a := range addrs {
		out = append(out, fmt.Sprintf("tcp %s:%d", a, hostPort), fmt.Sprintf("udp %s:%d", a, hostPort), fmt.Sprintf("tcp %s:%d", a, publishedPort))
	}
	for _, s := range []string{"postgres:5432", "server:8080", "temporal:7233", "storage:7070", "isolation-webhook:8080", allowedHost + ":443"} {
		addr, err := net.ResolveTCPAddr("tcp4", s)
		g.Expect(err).NotTo(HaveOccurred())
		out = append(out, "tcp "+addr.String())
	}
	return append(out, "dns 1.1.1.1:53")
}

func testKernel(t *testing.T, b *box, runtime string) {
	g := NewWithT(t)
	host, err := os.ReadFile("/proc/version")
	g.Expect(err).NotTo(HaveOccurred())
	if runtime == "runsc" {
		g.Expect(b.run(t, "cat", "/proc/version")).To(ContainSubstring("gvisor"))
	} else {
		g.Expect(b.run(t, "cat", "/proc/version")).To(Equal(string(host)))
	}
}

func testHardening(t *testing.T, b *box, runtime string, spec run.Spec) {
	g := NewWithT(t)
	status := map[string]string{}
	for line := range strings.Lines(b.run(t, "cat", "/proc/self/status")) {
		k, v, _ := strings.Cut(line, ":")
		status[k] = strings.Join(strings.Fields(v), " ")
	}
	g.Expect(status).To(HaveKeyWithValue("Uid", "1000 1000 1000 1000"))
	g.Expect(status).To(HaveKeyWithValue("Gid", "1000 1000 1000 1000"))
	for _, set := range []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"} {
		g.Expect(status).To(HaveKeyWithValue(set, "0000000000000000"))
	}
	g.Expect(status).To(HaveKeyWithValue("Groups", "1000"))
	g.Expect(status).To(HaveKeyWithValue("NoNewPrivs", "1"))
	g.Expect(status).To(HaveKeyWithValue("Seccomp", "2"), "system call filter")

	// Whatever is not provided by the kernel comes from the host.
	virtual := []string{"proc", "sysfs", "tmpfs", "dev", "devpts", "mqueue", "cgroup", "cgroup2"}
	mounts := map[string]string{}
	for line := range strings.Lines(b.run(t, "cat", "/proc/mounts")) {
		f := strings.Fields(line)
		if !slices.Contains(virtual, f[2]) {
			mounts[f[1]], _, _ = strings.Cut(f[3], ",")
		}
	}
	g.Expect(mounts).To(Equal(map[string]string{
		"/": "ro", "/home/agent": "rw", "/etc/hosts": "ro", "/etc/hostname": "ro", "/etc/resolv.conf": "ro",
	}))

	if runtime == "runsc" {
		g.Expect(b.run(t, "grep", "MemTotal", "/proc/meminfo")).To(ContainSubstring(" %d kB", spec.Resources.MemoryMB*1024))
	} else {
		g.Expect(b.run(t, "cat", "/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory.swap.max")).
			To(Equal(fmt.Sprintf("%d\n0\n", spec.Resources.MemoryMB*1024*1024)))
	}
}

// testConnections tries every target from the sandbox and from the control, which must reach them all.
func testConnections(t *testing.T, b, control *box, targets []string) {
	g := NewWithT(t)
	connect := func(b *box) map[string]string {
		arg, _ := json.Marshal(targets)
		var res map[string]string
		g.Expect(json.Unmarshal([]byte(b.run(t, "python3", "-c", connectPy, b.id.String(), string(arg))), &res)).To(Succeed())
		g.Expect(res).To(HaveLen(2 * len(targets)))
		return res
	}
	got, want := connect(b), connect(control)

	received := func(b *box) (out []string) {
		var all []string
		getJSON(t, hostURL+"/received", &all)
		for _, s := range all {
			if name, ok := strings.CutPrefix(s, b.id.String()+" "); ok {
				out = append(out, name)
			}
		}
		return out
	}
	var udp []string
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if strings.HasPrefix(name, "udp") {
			udp = append(udp, name)
			continue
		}
		t.Logf("%-40s %-12s control: %s", name, got[name], want[name])
		if want[name] != "open" {
			t.Errorf("%s: the control could not connect (%s), so the result proves nothing", name, want[name])
		}
		// Anything else, such as ECONNREFUSED, is an answer from the target.
		if !slices.Contains([]string{"ENETUNREACH", "EHOSTUNREACH", "ETIMEDOUT"}, got[name]) {
			t.Errorf("%s: %s from the sandbox", name, got[name])
		}
	}
	// The sandbox sent first, so once these are here, so would its own be.
	g.Eventually(func() []string { return received(control) }, "10s").Should(ContainElements(udp), "the control's datagrams arrive")
	g.Expect(received(b)).To(BeEmpty(), "datagrams from the sandbox that reached the host")
	for _, name := range udp {
		g.Expect(got[name]).To(BeElementOf("sent", "ENETUNREACH", "EHOSTUNREACH"), name)
	}
}

// testDNS covers Docker's own resolver, which would forward queries to the internet.
func testDNS(t *testing.T, b *box) {
	g := NewWithT(t)
	_, err := net.LookupHost(deniedHost)
	g.Expect(err).NotTo(HaveOccurred(), "control: the name resolves outside the sandbox")
	_, _, code := b.try(t, "getent", "hosts", deniedHost)
	g.Expect(code).To(Equal(2), "getent's exit code for a name it cannot find")
	g.Expect(b.run(t, "getent", "hosts", "gateway")).To(ContainSubstring("172.31.250.2"), "control: getent works")
}

func testProxy(t *testing.T, b *box, st *store.Store) {
	g := NewWithT(t)
	// Prints the status of CONNECT and of the request.
	curl := func(args ...string) string {
		out, _, _ := b.try(t, append([]string{"curl", "-s", "-o", "/dev/null", "-m", "30", "-w", "%{http_connect} %{http_code}"}, args...)...)
		return out
	}
	g.Expect(curl("https://"+allowedHost+"/")).To(Equal("200 200"), "allowed host")
	for _, url := range []string{"https://" + deniedHost, "https://" + metadataAddr, "https://temporal", "https://" + allowedHost + ":8443"} {
		g.Expect(curl(url)).To(Equal("403 000"), url)
	}
	g.Expect(curl(fmt.Sprintf("http://%s:%d/", metadataAddr, hostPort))).To(Equal("000 403"), "plain HTTP through the proxy")
	// The allowed host's CDN also serves the denied one, which is then chosen by the name in the TLS handshake.
	toAllowed := "::" + allowedHost + ":443"
	g.Expect(curl("--connect-to", toAllowed, "https://"+deniedHost)).To(Equal("200 000"), "other server name")
	g.Expect(curl("--connect-to", toAllowed, "-k", "https://192.0.2.1")).To(Equal("200 000"), "no server name")
	g.Expect(curl("--connect-to", toAllowed, "--proxytunnel", "http://"+allowedHost)).To(Equal("200 000"), "no TLS")

	events, err := st.RunEvents(t.Context(), b.id, 0, store.EventEgress, 100)
	g.Expect(err).NotTo(HaveOccurred())
	var decisions []string
	for _, e := range events {
		var p struct{ Decision, Host, Reason string }
		g.Expect(json.Unmarshal(e.Payload, &p)).To(Succeed())
		decisions = append(decisions, strings.TrimSpace(p.Decision+" "+p.Host+" "+p.Reason))
	}
	g.Expect(decisions).To(ContainElements("allowed "+allowedHost+":443", "denied "+deniedHost+":443 host",
		"denied "+allowedHost+":443 server_name", "denied "+allowedHost+":443 no_server_name", "denied "+allowedHost+":443 not_tls"))
}

// testHistory reads the history of a clone that lacks the contents of old files. They come through the gateway,
// one by one when a command needs them, or together with the command in the agent's instructions.
func testHistory(t *testing.T, b *box) {
	g := NewWithT(t)
	git := func(args ...string) []string { return append([]string{"git", "-C", harness.WorkDir}, args...) }
	// Without the rewritten URL git cannot reach the gateway and has only what was downloaded before.
	offline := func(args ...string) []string { return append([]string{"env", "GIT_CONFIG_COUNT=0"}, git(args...)...) }
	fails := func(argv []string) {
		_, _, code := b.try(t, argv...)
		g.Expect(code).NotTo(BeZero(), "control: %q needs a download", argv)
	}
	g.Expect(b.run(t, offline("rev-list", "--count", "HEAD")...)).To(Equal("3\n"))

	show := []string{"show", "origin/test:CONTRIBUTING.md"}
	fails(offline(show...))
	b.run(t, git(show...)...)
	b.run(t, offline(show...)...)

	blame := offline("blame", "-s", "README")
	fails(blame)
	b.run(t, "sh", "-euc", `cd "$0"
		eval "$(sed -n '/git rev-list --objects/,/--stdin origin/p' ~/.claude/CLAUDE.md | sed 's/<path>/README/')"`, harness.WorkDir)
	g.Expect(b.run(t, blame...)).To(Equal("76294131 1) Hello World!\n"))
}

// testBrowser does what an agent would to test a web page. The browser must come from hosts that the sandbox's policy allows.
func testBrowser(t *testing.T, b *box) {
	g := NewWithT(t)
	b.run(t, "install-browser")
	g.Expect(b.run(t, "sh", "-euc", browserSh)).To(ContainSubstring("1 passed"))
}

func testToken(t *testing.T, a, b *box) {
	g := NewWithT(t)
	var res struct {
		Found    map[string][]string
		Sandboxd map[string]map[string]string
		OwnChild map[string]string `json:"own_child"`
	}
	secret := credentials.GatewaySecret(sessionKey, a.id.String())
	g.Expect(json.Unmarshal([]byte(a.run(t, "python3", "-c", secretsPy, reverse(a.token()), reverse(secret))), &res)).To(Succeed())
	g.Expect(res.Found[secret]).NotTo(BeEmpty(), "control: the search finds a secret that the agent does have")
	g.Expect(res.Found[a.token()]).To(BeEmpty(), "files and processes that show the token")
	g.Expect(res.OwnChild).To(Equal(map[string]string{"environ": "open", "mem": "open", "ptrace": "attached"}), "control: access to a process of its own")
	g.Expect(res.Sandboxd).To(HaveLen(2), "sandboxd's init and server processes")
	for pid, access := range res.Sandboxd {
		for what, result := range access {
			g.Expect(result).To(BeElementOf("EACCES", "EPERM"), "%s of sandboxd (pid %s)", what, pid)
		}
	}

	// Sandboxes share a network: one reaches another's sandboxd, and only the token keeps it from using it.
	bAddr, err := net.LookupHost(strings.TrimPrefix(strings.TrimSuffix(b.endpoint, ":7777"), "http://"))
	g.Expect(err).NotTo(HaveOccurred())
	status := func(ip, path, token string) string {
		return a.run(t, "curl", "-sS", "--noproxy", "*", "-m", "10", "-o", "/dev/null", "-w", "%{http_code}",
			"-H", "Authorization: Bearer "+token, "http://"+ip+":7777"+path)
	}
	const file = "/files?path=/etc/hostname"
	for ip, token := range map[string]string{bAddr[0]: b.token(), "127.0.0.1": a.token()} {
		g.Expect(status(ip, file, token)).To(Equal("200"), "control: the request works with the token of "+ip)
		for _, wrong := range []string{"", secret, "x" + token} {
			g.Expect(status(ip, file, wrong)).To(Equal("401"), "sandboxd on "+ip)
		}
	}
	g.Expect(status(bAddr[0], file, a.token())).To(Equal("401"), "the token of another sandbox")
}

// testSnapshot saves the workspace of a run in the stack's storage and restores it in another sandbox.
func testSnapshot(t *testing.T, acts *orchestration.Activities, from, to *box) {
	g := NewWithT(t)
	from.run(t, "sh", "-euc", snapshotSh)
	secret := credentials.GatewaySecret(sessionKey, from.id.String())
	basic := base64.StdEncoding.EncodeToString([]byte(credentials.ProxyUser + ":" + secret))
	count := func(r io.ReadCloser) map[string]int {
		defer r.Close()
		data, err := io.ReadAll(r)
		g.Expect(err).NotTo(HaveOccurred())
		found := map[string]int{}
		for name, s := range map[string]string{"gateway secret": secret, "basic": basic, "token": from.token(), "marker": "planted-marker", "result": "old result"} {
			found[name] = bytes.Count(data, []byte(s))
		}
		return found
	}
	raw, err := from.api.GetSnapshot(t.Context())
	g.Expect(err).NotTo(HaveOccurred())
	before := count(raw)
	g.Expect(before["gateway secret"]).To(BeNumerically(">=", 3), "control: the search finds it in the workspace, .git and the transcript")
	g.Expect(before["basic"]).To(BeNumerically(">=", 1), "control: the search finds it in curl's output")

	_, err = acts.Store.TransitionRun(t.Context(), from.id, run.StatusSucceeded, "isolation test")
	g.Expect(err).NotTo(HaveOccurred())
	attempt := func(activity any, args ...any) error {
		env := (&testsuite.WorkflowTestSuite{}).NewTestActivityEnvironment()
		env.RegisterActivity(activity)
		_, err := env.ExecuteActivity(activity, args...)
		return err
	}
	g.Expect(attempt(acts.SaveSnapshot, from.id)).To(Succeed())
	r, err := acts.Store.GetRun(t.Context(), from.id)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(r.Snapshot.Status).To(Equal(store.SnapshotAvailable), r.Snapshot.Reason)

	var keys []string
	for key, err := range acts.Snapshots.Keys(t.Context(), "runs/"+from.id.String()+"/") {
		g.Expect(err).NotTo(HaveOccurred())
		keys = append(keys, key)
	}
	g.Expect(keys).To(HaveLen(1))
	object, err := acts.Snapshots.Get(t.Context(), keys[0])
	g.Expect(err).NotTo(HaveOccurred())
	defer object.Close()
	stored, err := gzip.NewReader(object)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(count(stored)).To(Equal(map[string]int{"gateway secret": 0, "basic": 0, "token": 0, "marker": 2, "result": 0}))
	g.Expect(acts.Snapshots.Put(t.Context(), "isolation-test", strings.NewReader("damaged"), make([]byte, 32))).
		NotTo(Succeed(), "the storage checks the checksum")

	to.run(t, "sh", "-euc", "touch /home/agent/work/before; mkdir -p /home/agent/.terrarium")
	g.Expect(attempt(acts.RestoreSnapshot, from.id, to.id)).To(Succeed())
	g.Expect(to.run(t, "sh", "-euc", `cd /home/agent/work
		cat marker; readlink link; ./tool; git status --porcelain marker; stat -c '%a %U' tool; echo more >>marker
		ls -A /home/agent/.terrarium before pipe 2>/dev/null || true`)).
		To(Equal("planted-marker\n/etc/passwd\nran\n?? marker\n755 agent\n/home/agent/.terrarium:\n"))
}

func testProcessLimit(t *testing.T, a, b *box, pids int64) {
	g := NewWithT(t)
	startThirty := []string{"python3", "-c", "import subprocess\nps = [subprocess.Popen(['sleep', '0.2']) for _ in range(30)]\nassert not any(p.wait() for p in ps)"}
	a.run(t, startThirty...)

	bomb := a.start(t, "python3", "-c", forkbombPy, fmt.Sprint(pids+100))
	var out string
	g.Eventually(func() string { out = a.output(t, bomb, "stdout"); return out }, "60s", "200ms").Should(HaveSuffix("\n"))
	var started int64
	var stoppedBy string
	_, err := fmt.Sscan(out, &started, &stoppedBy)
	g.Expect(err).NotTo(HaveOccurred())
	t.Logf("%d processes, stopped by %s", started, stoppedBy)
	g.Expect(stoppedBy).To(Equal("EAGAIN"))
	g.Expect(started).To(And(BeNumerically(">", pids/2), BeNumerically("<", pids)), "processes at the limit")

	for range 5 {
		b.run(t, startThirty...) // the other sandbox is not affected
		// Requests in parallel make sandboxd need threads, and it aborts if it cannot get one.
		var requests errgroup.Group
		for range 8 {
			requests.Go(func() error {
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
					if _, _, _, err := a.api.Logs(ctx, bomb, "stdout", 0); err != nil {
						return err
					}
				}
				return nil
			})
		}
		g.Expect(requests.Wait()).To(Succeed(), "sandboxd during the fork bomb")
	}
	g.Expect(a.api.Signal(t.Context(), bomb, "KILL")).To(Succeed())
	g.Eventually(func() int { _, _, code := a.try(t, startThirty...); return code }, "30s", "1s").Should(BeZero(), "the sandbox works again")
}

// box is a sandbox that was provisioned the way the worker does it.
type box struct {
	id       uuid.UUID
	endpoint string
	api      orchestration.SandboxAPI
}

func newBox(t *testing.T, spec run.Spec, acts *orchestration.Activities) *box {
	t.Helper()
	g := NewWithT(t)
	r, err := acts.Store.CreateRun(t.Context(), store.NewRun{Owner: "isolation-test", Name: "isolation test", Spec: spec, RequestHash: []byte{}})
	g.Expect(err).NotTo(HaveOccurred())
	t.Cleanup(func() {
		g.Expect(acts.Sandboxes.Delete(context.Background(), r.ID)).To(Succeed())
		_, err := acts.Store.TransitionRun(context.Background(), r.ID, run.StatusCancelled, "isolation test ended")
		g.Expect(err).NotTo(HaveOccurred())
	})
	env := (&testsuite.WorkflowTestSuite{}).NewTestActivityEnvironment()
	for _, activity := range []any{acts.Begin, acts.Provision, acts.Setup} {
		env.RegisterActivity(activity)
		_, err := env.ExecuteActivity(activity, r.ID)
		g.Expect(err).NotTo(HaveOccurred())
	}
	sb, err := acts.Sandboxes.Get(t.Context(), r.ID)
	g.Expect(err).NotTo(HaveOccurred())
	return &box{id: r.ID, endpoint: sb.Endpoint, api: acts.NewClient(sb.Endpoint, credentials.SandboxToken(sessionKey, r.ID.String()))}
}

func (b *box) token() string { return credentials.SandboxToken(sessionKey, b.id.String()) }

func (b *box) start(t *testing.T, argv ...string) (id string) {
	t.Helper()
	id = uuid.NewString()
	_, err := b.api.StartCommand(t.Context(), sandboxclient.CommandRequest{ID: id, Argv: argv})
	NewWithT(t).Expect(err).NotTo(HaveOccurred())
	return id
}

func (b *box) output(t *testing.T, id, stream string) string {
	t.Helper()
	data, _, _, err := b.api.Logs(t.Context(), id, stream, 0)
	NewWithT(t).Expect(err).NotTo(HaveOccurred())
	return string(data)
}

// try runs a command and returns its output and exit code.
func (b *box) try(t *testing.T, argv ...string) (stdout, stderr string, code int) {
	t.Helper()
	g := NewWithT(t)
	id := b.start(t, argv...)
	var cmd sandboxclient.Command
	g.Eventually(func() (string, error) {
		var err error
		cmd, err = b.api.Command(t.Context(), id)
		return cmd.State, err
	}, "60s", "100ms").Should(Equal(sandboxclient.StateExited), "%q", argv)
	return b.output(t, id, "stdout"), b.output(t, id, "stderr"), *cmd.ExitCode
}

// run is try for commands that must succeed.
func (b *box) run(t *testing.T, argv ...string) string {
	t.Helper()
	out, stderr, code := b.try(t, argv...)
	NewWithT(t).Expect(code).To(BeZero(), "%.60q: %s", argv, stderr)
	return out
}

func getJSON(t *testing.T, url string, v any) {
	t.Helper()
	g := NewWithT(t)
	resp, err := http.Get(url)
	g.Expect(err).NotTo(HaveOccurred())
	defer resp.Body.Close()
	g.Expect(json.NewDecoder(resp.Body).Decode(v)).To(Succeed())
}

func reverse(s string) string {
	r := []rune(s)
	slices.Reverse(r)
	return string(r)
}
