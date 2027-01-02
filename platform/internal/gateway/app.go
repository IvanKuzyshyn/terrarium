package gateway

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// GitHubApp is a credential for the repositories that the app is installed on.
type GitHubApp struct {
	ClientID string
	Key      *rsa.PrivateKey
}

// ParseGitHubApp takes the private key as GitHub lets its owner download it.
func ParseGitHubApp(clientID string, privateKey []byte) (*GitHubApp, error) {
	block, _ := pem.Decode(privateKey)
	if block == nil {
		return nil, errors.New("the private key is not a PEM file")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		// Not err, which is about the content.
		return nil, errors.New("the private key is not an RSA key as GitHub makes them")
	}
	if clientID == "" {
		return nil, errors.New("there is a private key, but no client ID")
	}
	return &GitHubApp{clientID, key}, nil
}

// jwt proves to GitHub that the gateway is the app. It is good only for getting tokens of installations.
func (a GitHubApp) jwt(now time.Time) (string, error) {
	encode := base64.RawURLEncoding.EncodeToString
	// GitHub advises to start a minute ago, in case the clocks differ, and accepts at most 10 minutes.
	claims := fmt.Sprintf(`{"iss":%q,"iat":%d,"exp":%d}`, a.ClientID, now.Add(-time.Minute).Unix(), now.Add(5*time.Minute).Unix())
	unsigned := encode([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + encode([]byte(claims))
	sum := sha256.Sum256([]byte(unsigned))
	signature, err := rsa.SignPKCS1v15(rand.Reader, a.Key, crypto.SHA256, sum[:])
	return unsigned + "." + encode(signature), err
}

// What a token may do. Each has only what its requests need, and reading the repository's metadata.
var (
	forRuns     = map[string]string{"contents": "write", "pull_requests": "write"}
	forMentions = map[string]string{"issues": "write", "pull_requests": "write"}
)

const (
	// GitHub's tokens last an hour. A new one is needed early enough for a long clone to finish with the old one.
	renewBefore = 5 * time.Minute
	// recheckInstalled is how long the gateway takes the app for not installed.
	recheckInstalled = time.Minute
)

// githubAuth is the credential of one request to GitHub, or none.
type githubAuth struct {
	token string
	from  *appToken // nil if it is not the app's
}

// githubAuthFor chooses the credential for a run's repository: the app's where it is installed, otherwise the token
// from the deployment's settings, if any. An app that does not work is an error, and not a reason to use the other one:
// that could hide for months that the deployment does not use the credential its operator thinks.
func (g *Gateway) githubAuthFor(ctx context.Context, repo string) (githubAuth, error) {
	if g.app != nil {
		auth, err := g.app.auth(ctx, repo, forRuns)
		if err != nil || auth.token != "" {
			return auth, err
		}
	}
	token, _ := g.github.get()
	return githubAuth{token: token}, nil
}

// githubApp gets tokens for single repositories and keeps them while they are valid.
type githubApp struct {
	GitHubApp
	g      *Gateway
	mu     sync.Mutex
	tokens map[string]*appToken // by repository and permissions
}

type appToken struct {
	mu    sync.Mutex // held while GitHub is asked, so that it is asked once
	token string     // "" if the app is not installed
	slug  string
	until time.Time
}

// auth returns no token if the app is not installed on repo.
func (a *githubApp) auth(ctx context.Context, repo string, permissions map[string]string) (githubAuth, error) {
	key := fmt.Sprint(strings.ToLower(repo), permissions)
	a.mu.Lock()
	t := a.tokens[key]
	if t == nil {
		t = &appToken{}
		a.tokens[key] = t
	}
	a.mu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if time.Now().Before(t.until) {
		return githubAuth{t.token, t}, nil
	}
	err := a.renew(ctx, t, repo, permissions)
	return githubAuth{t.token, t}, err
}

func (a *githubApp) renew(ctx context.Context, t *appToken, repo string, permissions map[string]string) error {
	t.token = ""
	jwt, err := a.jwt(time.Now())
	if err != nil {
		return fmt.Errorf("GitHub App: %w", err)
	}
	request := func(path string) githubReq {
		return githubReq{kind: githubOwn, upstream: a.g.githubURL(a.g.githubAPIBase, path, ""), auth: githubAuth{token: jwt}}
	}
	var installation struct {
		ID   int64  `json:"id"`
		Slug string `json:"app_slug"`
	}
	status, err := a.g.getGitHub(ctx, request("/repos/"+repo+"/installation"), &installation)
	if status == http.StatusNotFound {
		t.until = time.Now().Add(recheckInstalled)
		return nil
	}
	if err != nil {
		return fmt.Errorf("GitHub App: find its installation on %s: %w", repo, err)
	}
	_, name, _ := strings.Cut(repo, "/")
	var answer struct {
		Token   string    `json:"token"`
		Expires time.Time `json:"expires_at"`
	}
	_, err = a.g.postGitHub(ctx, request(fmt.Sprintf("/app/installations/%d/access_tokens", installation.ID)),
		map[string]any{"repositories": []string{name}, "permissions": permissions}, &answer)
	if err != nil {
		return fmt.Errorf("GitHub App: get a token for %s: %w", repo, err)
	}
	t.token, t.slug, t.until = answer.Token, installation.Slug, answer.Expires.Add(-renewBefore)
	return nil
}

// forget drops a token that GitHub refused before its time, for example because the app was installed anew.
func (a *githubApp) forget(auth githubAuth) {
	if auth.from == nil {
		return
	}
	auth.from.mu.Lock()
	defer auth.from.mu.Unlock()
	if auth.from.token == auth.token {
		auth.from.until = time.Time{}
	}
}
