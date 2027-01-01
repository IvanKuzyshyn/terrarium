// Package sandbox allocates and destroys sandboxes. Docker is the local provider; the interface
// is what a microVM/Kubernetes provider would implement in the real setup.
package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"terrarium/internal/run"
)

var ErrNotFound = errors.New("sandbox not found")

const (
	namePrefix    = "terrarium-sbx-"
	labelManaged  = "terrarium.managed"
	labelInstance = "terrarium.instance"
	sandboxdPort  = 7777
	apiVersion    = "v1.47"
)

type CreateRequest struct {
	RunID        uuid.UUID
	Image        string
	Env          map[string]string
	Resources    run.Resources
	SandboxToken string
}

type Sandbox struct {
	RunID       uuid.UUID
	ContainerID string
	Endpoint    string // sandboxd base URL reachable from the worker
	Running     bool
}

type Provider interface {
	// Create is idempotent by run id: an existing sandbox is returned (and started) as is.
	Create(ctx context.Context, req CreateRequest) (Sandbox, error)
	Get(ctx context.Context, runID uuid.UUID) (Sandbox, error)
	// Delete removes the sandbox and its home volume, also if the response to its creation was lost;
	// deleting a missing sandbox is not an error.
	Delete(ctx context.Context, runID uuid.UUID) error
	List(ctx context.Context) ([]Sandbox, error)
}

type Docker struct {
	network  string
	instance string
	hosts    []string
	hc       *http.Client
}

// NewDocker talks to the Engine API on a unix socket. Sandboxes join only `network`. `instance`
// labels this deployment's sandboxes so orphan cleanup never touches another stack's containers.
// `hosts` are the "name:ip" pairs sandboxes can resolve.
func NewDocker(socketPath, network, instance string, hosts []string) *Docker {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socketPath)
	}}
	// A hung daemon must not stall the worker forever.
	return &Docker{network: network, instance: instance, hosts: hosts, hc: &http.Client{Transport: tr, Timeout: 60 * time.Second}}
}

// The name is deterministic, so a sandbox can be found without having seen the response to its creation.
func containerName(id uuid.UUID) string { return namePrefix + id.String() }
func volumeName(id uuid.UUID) string    { return "terrarium-home-" + id.String() }

// endpoint relies on Docker DNS, which works for the worker because it is a plain container.
func endpoint(id uuid.UUID) string {
	return fmt.Sprintf("http://%s:%d", containerName(id), sandboxdPort)
}

func (d *Docker) Create(ctx context.Context, req CreateRequest) (Sandbox, error) {
	env := make([]string, 0, len(req.Env)+1)
	for k, v := range req.Env {
		env = append(env, k+"="+v)
	}
	env = append(env, "SANDBOXD_TOKEN="+req.SandboxToken)
	sort.Strings(env)

	body := map[string]any{
		"Image":  req.Image,
		"Env":    env,
		"Labels": map[string]string{labelManaged: "true", labelInstance: d.instance},
		// Explicit, so an image without USER never runs the agent as root.
		"User": "1000:1000",
		"HostConfig": map[string]any{
			"NetworkMode":    d.network,
			"ExtraHosts":     d.hosts, // Docker DNS does not work under gVisor
			"ReadonlyRootfs": true,
			"Tmpfs":          map[string]string{"/tmp": "rw,nosuid,nodev,size=512m"},
			"Mounts": []map[string]any{{
				"Type": "volume", "Source": volumeName(req.RunID), "Target": "/home/agent",
			}},
			"CapDrop":       []string{"ALL"},
			"SecurityOpt":   []string{"no-new-privileges:true"},
			"PidsLimit":     req.Resources.PIDs,
			"NanoCpus":      int64(req.Resources.CPUs * 1e9),
			"Memory":        req.Resources.MemoryMB * 1024 * 1024,
			"MemorySwap":    req.Resources.MemoryMB * 1024 * 1024, // equal to Memory: no swap
			"RestartPolicy": map[string]string{"Name": "no"},
		},
	}
	q := url.Values{"name": {containerName(req.RunID)}}
	status, err := d.do(ctx, http.MethodPost, "/containers/create?"+q.Encode(), body, nil)
	if err != nil && status != http.StatusConflict {
		return Sandbox{}, fmt.Errorf("create container: %w", err)
	}
	// 409: a previous attempt already created it; start and return the same container.
	if status, err := d.do(ctx, http.MethodPost, "/containers/"+containerName(req.RunID)+"/start", nil, nil); err != nil && status != http.StatusNotModified {
		return Sandbox{}, fmt.Errorf("start container: %w", err)
	}
	return d.Get(ctx, req.RunID)
}

func (d *Docker) Get(ctx context.Context, id uuid.UUID) (Sandbox, error) {
	var info struct {
		ID    string `json:"Id"`
		State struct {
			Running bool `json:"Running"`
		} `json:"State"`
	}
	status, err := d.do(ctx, http.MethodGet, "/containers/"+containerName(id)+"/json", nil, &info)
	if status == http.StatusNotFound {
		return Sandbox{}, ErrNotFound
	}
	if err != nil {
		return Sandbox{}, err
	}
	return Sandbox{RunID: id, ContainerID: info.ID, Endpoint: endpoint(id), Running: info.State.Running}, nil
}

func (d *Docker) Delete(ctx context.Context, id uuid.UUID) error {
	status, err := d.do(ctx, http.MethodDelete, "/containers/"+containerName(id)+"?force=true", nil, nil)
	if err != nil && status != http.StatusNotFound {
		return fmt.Errorf("remove container: %w", err)
	}
	status, err = d.do(ctx, http.MethodDelete, "/volumes/"+volumeName(id)+"?force=true", nil, nil)
	if err != nil && status != http.StatusNotFound {
		return fmt.Errorf("remove volume: %w", err)
	}
	return nil
}

func (d *Docker) List(ctx context.Context) ([]Sandbox, error) {
	filters, _ := json.Marshal(map[string][]string{"label": {labelManaged + "=true", labelInstance + "=" + d.instance}})
	var list []struct {
		ID    string   `json:"Id"`
		State string   `json:"State"`
		Names []string `json:"Names"`
	}
	if _, err := d.do(ctx, http.MethodGet, "/containers/json?all=true&filters="+url.QueryEscape(string(filters)), nil, &list); err != nil {
		return nil, err
	}
	out := make([]Sandbox, 0, len(list))
	for _, c := range list {
		if len(c.Names) == 0 {
			continue // a container that is being removed
		}
		id, err := uuid.Parse(strings.TrimPrefix(c.Names[0], "/"+namePrefix))
		if err != nil {
			continue
		}
		out = append(out, Sandbox{RunID: id, ContainerID: c.ID, Endpoint: endpoint(id), Running: c.State == "running"})
	}
	return out, nil
}

// do returns the HTTP status even on error so callers can treat 404/409/304 as idempotent outcomes.
func (d *Docker) do(ctx context.Context, method, path string, in, out any) (int, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker/"+apiVersion+path, body)
	if err != nil {
		return 0, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, fmt.Errorf("docker %s %s: %d %s", method, path, resp.StatusCode, bytes.TrimSpace(msg))
	}
	if out != nil {
		return resp.StatusCode, json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode, nil
}
