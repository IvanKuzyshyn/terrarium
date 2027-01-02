// Package repoconfig asks the gateway, which holds the GitHub token, for the config file of a run's repository.
// See docs/contracts/gateway.md.
package repoconfig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// Name is the path of the file in the repository.
const Name = ".terrarium.yaml"

// MaxBytes is how large the file may be.
const MaxBytes = 16 << 10

// File is the gateway's answer.
type File struct {
	// Commit is the head of the default branch that the file was read from. Empty: the repository has no commits.
	Commit string `json:"commit,omitempty"`
	// Found is false if that commit has no such file.
	Found   bool   `json:"found"`
	Content []byte `json:"content,omitempty"`
}

// ErrUnavailable means that there is no answer now, but there may be one later.
var ErrUnavailable = errors.New("the repository's config file could not be read")

// timeout is longer than the gateway waits for GitHub.
const timeout = 20 * time.Second

// Read returns the file of the run that githubURL (harness.GitHubURL) belongs to. Unless the error is
// ErrUnavailable, it says what is wrong with the file.
func Read(ctx context.Context, githubURL string) (File, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, githubURL+"/config", nil)
	if err != nil {
		return File{}, errors.New("invalid gateway address") // the cause would quote the run's secret
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return File{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	var body struct {
		File
		Error string `json:"error"`
	}
	err = json.NewDecoder(resp.Body).Decode(&body)
	switch {
	case err == nil && resp.StatusCode == http.StatusOK:
		return body.File, nil
	case err == nil && resp.StatusCode == http.StatusUnprocessableEntity:
		return File{}, errors.New(body.Error)
	case body.Error == "":
		body.Error = fmt.Sprintf("the gateway answered %d", resp.StatusCode)
	}
	return File{}, fmt.Errorf("%w: %s", ErrUnavailable, body.Error)
}
