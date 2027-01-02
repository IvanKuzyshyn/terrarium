package gateway

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"terrarium/internal/repoconfig"
	"terrarium/internal/store"
)

// foundConfig is what fetchConfig found out about a commit.
type foundConfig struct {
	file   repoconfig.File
	status int
	err    error
}

// serveConfig answers with the config file on the default branch of the run's repository, 422 with what is wrong
// with it, or 503 if GitHub gives no answer now.
func (g *Gateway) serveConfig(w http.ResponseWriter, r *http.Request, s store.GatewayRun, auth githubAuth) {
	f, status, err := g.fetchConfig(r.Context(), s.Repo, auth)
	if err != nil {
		slog.Warn("repository config", "run", s.ID, "repo", s.Repo, "err", err)
		writeError(w, status, err.Error())
		return
	}
	slog.Info("repository config", "run", s.ID, "repo", s.Repo, "commit", f.Commit, "found", f.Found)
	writeJSON(w, http.StatusOK, f)
}

// fetchConfig returns the status to answer with if it fails.
func (g *Gateway) fetchConfig(ctx context.Context, repo string, auth githubAuth) (repoconfig.File, int, error) {
	ctx, cancel := context.WithTimeout(ctx, githubTimeout)
	defer cancel()
	get := func(path, query string, into any) (int, error) {
		return g.getGitHub(ctx, githubReq{kind: githubConfig, upstream: g.githubURL(g.githubAPIBase, "/repos/"+repo+path, query), auth: auth}, into)
	}
	var f repoconfig.File
	// Without a branch in the request, GitHub starts at the head of the default one.
	var commits []struct {
		SHA    string `json:"sha"`
		Commit struct {
			Tree struct {
				SHA string `json:"sha"`
			} `json:"tree"`
		} `json:"commit"`
	}
	switch status, err := get("/commits", "per_page=1", &commits); {
	case status == http.StatusConflict: // GitHub's answer for a repository without commits
		return f, 0, nil
	case status == http.StatusNotFound:
		return f, http.StatusUnprocessableEntity, fmt.Errorf("repository %s does not exist, or this deployment cannot read it", repo)
	case err != nil:
		return f, http.StatusServiceUnavailable, err
	case len(commits) != 1 || commits[0].SHA == "" || commits[0].Commit.Tree.SHA == "":
		return f, http.StatusServiceUnavailable, errors.New("GitHub's answer is not readable")
	}
	f.Commit = commits[0].SHA
	if known, ok := g.configs.Load(repo); ok && known.(foundConfig).file.Commit == f.Commit {
		c := known.(foundConfig)
		return c.file, c.status, c.err
	}
	// What a commit has does not change, so the two requests below are needed only once.
	done := func(status int, err error) (repoconfig.File, int, error) {
		g.configs.Store(repo, foundConfig{f, status, err})
		return f, status, err
	}
	wrong := func(problem string) (repoconfig.File, int, error) {
		return done(http.StatusUnprocessableEntity, fmt.Errorf("%s at commit %s: %s", repoconfig.Name, f.Commit, problem))
	}

	// The directory and not the file, because GitHub would follow a symbolic link.
	var root struct {
		Tree []struct {
			Path string `json:"path"`
			Mode string `json:"mode"`
			Size int64  `json:"size"`
			SHA  string `json:"sha"`
		} `json:"tree"`
	}
	if _, err := get("/git/trees/"+commits[0].Commit.Tree.SHA, "", &root); err != nil {
		return f, http.StatusServiceUnavailable, err
	}
	blob := ""
	for _, e := range root.Tree {
		switch {
		case e.Path == ".terrarium.yml":
			// Ignoring it would leave out a deny that somebody relies on.
			return wrong("the file is called " + e.Path + " and must be renamed")
		case e.Path != repoconfig.Name:
		case e.Mode != "100644" && e.Mode != "100755":
			return wrong("is not a regular file, but a directory, symbolic link or submodule")
		case e.Size > repoconfig.MaxBytes:
			return wrong(fmt.Sprintf("is larger than %d KB", repoconfig.MaxBytes>>10))
		default:
			blob = e.SHA
		}
	}
	if blob == "" {
		return done(0, nil)
	}

	var content struct {
		Content string `json:"content"`
	}
	if _, err := get("/git/blobs/"+blob, "", &content); err != nil {
		return f, http.StatusServiceUnavailable, err
	}
	var err error
	if f.Content, err = base64.StdEncoding.DecodeString(content.Content); err != nil {
		return f, http.StatusServiceUnavailable, errors.New("GitHub's answer is not readable")
	}
	f.Found = true
	return done(0, nil)
}
