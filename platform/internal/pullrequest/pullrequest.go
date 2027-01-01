// Package pullrequest asks the gateway, which holds the GitHub token, to check the pull request a run
// submits as its result. The agent's submit-result asks so that the agent can still correct it, and the
// worker asks again after the agent has exited, because only that answer cannot be forged.
// See docs/contracts/gateway.md.
package pullrequest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Checked is the gateway's answer for a pull request that can be a result.
type Checked struct {
	// Commit is the head of the pull request when it was checked.
	Commit string `json:"commit"`
	// Branch is the one the pull request is from.
	Branch string `json:"branch"`
}

// ErrUnavailable means that there is no answer now, but there may be one later.
var ErrUnavailable = errors.New("could not be checked")

// timeout is longer than the gateway waits for GitHub.
const timeout = 20 * time.Second

// Check returns an error that says what is wrong if the pull request cannot be the result of the run
// that githubURL (harness.GitHubURL) belongs to.
func Check(ctx context.Context, githubURL string, number int) (Checked, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/check/pulls/%d", githubURL, number), nil)
	if err != nil {
		return Checked{}, errors.New("invalid gateway address") // the cause would quote the run's secret
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return Checked{}, fmt.Errorf("pull request #%d %w: %w", number, ErrUnavailable, err)
	}
	defer resp.Body.Close()
	var body struct {
		Checked
		Error string `json:"error"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body)
	switch {
	case err == nil && resp.StatusCode == http.StatusOK && body.Commit != "":
		return body.Checked, nil
	case err == nil && resp.StatusCode >= 400 && resp.StatusCode < 500:
		return Checked{}, fmt.Errorf("pull request #%d: %s", number, body.Error)
	case body.Error == "":
		body.Error = fmt.Sprintf("the gateway answered %d", resp.StatusCode)
	}
	return Checked{}, fmt.Errorf("pull request #%d %w: %s", number, ErrUnavailable, body.Error)
}
