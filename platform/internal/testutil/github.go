package testutil

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// GitHub answers what the gateway asks GitHub's API about files, from a real repository. Its default branch is trunk.
type GitHub struct{ dir string }

func NewGitHub(t testing.TB) *GitHub {
	t.Helper()
	h := &GitHub{filepath.Join(t.TempDir(), "hello.git")}
	if out, err := exec.Command("git", "init", "--quiet", "--bare", "--initial-branch=trunk", h.dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	return h
}

// Commit makes files, by path, all that the branch contains, and returns the commit. A path can begin with a mode
// and a space.
func (h *GitHub) Commit(t testing.TB, branch string, files map[string]string) string {
	t.Helper()
	index := "GIT_INDEX_FILE=" + filepath.Join(t.TempDir(), "index")
	git := func(stdin string, args ...string) string {
		out, err := h.git(stdin, index, args...)
		if err != nil {
			t.Fatalf("git %s: %v", args[0], err)
		}
		return strings.TrimSpace(string(out))
	}
	for path, content := range files {
		mode := "100644"
		if m, p, ok := strings.Cut(path, " "); ok {
			mode, path = m, p
		}
		git("", "update-index", "--add", "--cacheinfo", mode+","+git(content, "hash-object", "-w", "--stdin")+","+path)
	}
	args := []string{"-c", "user.name=test", "-c", "user.email=test@example.com", "commit-tree", "-m", "test", git("", "write-tree")}
	if parent, err := h.git("", "", "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		args = append(args, "-p", strings.TrimSpace(string(parent)))
	}
	commit := git("", args...)
	git("", "update-ref", "refs/heads/"+branch, commit)
	return commit
}

func (h *GitHub) git(stdin, env string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"--git-dir", h.dir}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append(os.Environ(), env)
	return cmd.Output()
}

func (h *GitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, path, ok := strings.Cut(r.URL.Path, "/repos/octo/hello/")
	kind, sha, _ := strings.Cut(strings.TrimPrefix(path, "git/"), "/")
	var answer any
	switch {
	case ok && path == "commits" && r.URL.RawQuery == "per_page=1":
		out, err := h.git("", "", "log", "-1", "--format=%H %T", "HEAD")
		if err != nil {
			http.Error(w, `{"message":"Git Repository is empty."}`, http.StatusConflict)
			return
		}
		f := strings.Fields(string(out))
		answer = []any{map[string]any{"sha": f[0], "commit": map[string]any{"message": "test", "tree": map[string]any{"sha": f[1]}}}}
	case ok && kind == "trees":
		out, err := h.git("", "", "ls-tree", "-l", sha)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		entries := []any{}
		for line := range bytes.Lines(out) {
			meta, name, _ := strings.Cut(strings.TrimSpace(string(line)), "\t")
			f := strings.Fields(meta)
			entry := map[string]any{"path": name, "mode": f[0], "type": f[1], "sha": f[2]}
			if size, err := strconv.Atoi(f[3]); err == nil {
				entry["size"] = size
			}
			entries = append(entries, entry)
		}
		answer = map[string]any{"sha": sha, "tree": entries, "truncated": false}
	case ok && kind == "blobs":
		out, err := h.git("", "", "cat-file", "blob", sha)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		content := base64.StdEncoding.EncodeToString(out)
		for i := 60; i < len(content); i += 61 { // GitHub breaks the lines
			content = content[:i] + "\n" + content[i:]
		}
		answer = map[string]any{"sha": sha, "size": len(out), "encoding": "base64", "content": content + "\n"}
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}
