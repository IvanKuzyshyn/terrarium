package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
)

// fileToken holds a credential read from a file (an API key, the GitHub token). The file is read on
// first use and re-tried while missing or empty, so the credential can be provisioned without
// restarting the gateway.
type fileToken struct {
	path  string
	mu    sync.Mutex
	token string
}

func (c *fileToken) get() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == "" && c.path != "" {
		if b, err := os.ReadFile(c.path); err == nil {
			c.token = strings.TrimSpace(string(b))
		}
	}
	return c.token, c.token != ""
}

// provider is a model API and the key the gateway calls it with.
type provider struct {
	name    string
	base    *url.URL
	key     *fileToken
	setAuth func(h http.Header, key string)
}

func anthropicAuth(h http.Header, key string) { h.Set("X-Api-Key", key) }
func openAIAuth(h http.Header, key string)    { h.Set("Authorization", "Bearer "+key) }

func (p *provider) missingKey() string {
	return p.name + " API key is not configured: run `mise run credentials`, then `mise run up`"
}

// clientCredentialHeaders authenticate a request or choose which account it is billed to. The
// sandbox's values never go upstream.
var clientCredentialHeaders = []string{
	"Authorization",
	"X-Api-Key",
	"Cookie",
	"OpenAI-Organization",
	"OpenAI-Project",
	"ChatGPT-Account-ID",
	"X-OpenAI-Actor-Authorization",
}

// hideRejectedKey replaces an upstream 401. OpenAI's quotes part of the key, and both harnesses
// would tell the engineer to log in, which cannot fix the gateway's key. 400 because the harnesses
// do not retry it.
func (p *provider) hideRejectedKey(resp *http.Response) {
	resp.Body.Close()
	b, _ := json.Marshal(map[string]string{
		"error": p.name + " rejected the configured API key: run `mise run credentials`, then `mise run up`",
	})
	resp.StatusCode, resp.Status = http.StatusBadRequest, ""
	resp.Header = http.Header{"Content-Type": {"application/json"}}
	resp.Body = io.NopCloser(bytes.NewReader(b))
	resp.ContentLength = int64(len(b))
}
