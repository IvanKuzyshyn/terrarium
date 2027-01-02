package testutil

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// GitHubApp is the part of GitHub's API that a GitHub App and mentions use, for the app "terra" that is installed on
// octo/hello. Like GitHub, it checks what each token is good for. Lock it to read or change the fields.
type GitHubApp struct {
	sync.Mutex
	Key      *rsa.PrivateKey
	ClientID string
	// Installed is false if the app is not installed.
	Installed bool
	// Lifetime is how long tokens are valid.
	Lifetime time.Duration
	// Tokens are those that were given out, the newest last.
	Tokens []GitHubToken
	// Permissions are what the collaborators endpoint says, by login. Each user's id is the length of the login.
	Permissions map[string]string
	Comments    []GitHubComment
	// Before, if set, can answer a request instead, by returning true.
	Before func(w http.ResponseWriter, r *http.Request) bool
	// LoseAnswers is how many comments are stored without the client getting to know.
	LoseAnswers int
	Requests    []string
}

type GitHubToken struct {
	Token        string
	Repositories []string
	Permissions  map[string]string
	Expires      time.Time
}

type GitHubComment struct {
	Issue   string
	Body    string
	Login   string
	Created time.Time
}

func NewGitHubApp(t testing.TB) *GitHubApp {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return &GitHubApp{Key: key, ClientID: "client-id", Installed: true, Lifetime: time.Hour, Permissions: map[string]string{}}
}

// Do changes the fields while nobody else uses them.
func (a *GitHubApp) Do(change func()) {
	a.Lock()
	defer a.Unlock()
	change()
}

// Posted are the comments so far.
func (a *GitHubApp) Posted() []GitHubComment {
	a.Lock()
	defer a.Unlock()
	return slices.Clone(a.Comments)
}

// GivenOut are the tokens so far.
func (a *GitHubApp) GivenOut() []GitHubToken {
	a.Lock()
	defer a.Unlock()
	return slices.Clone(a.Tokens)
}

// PEM is the private key as GitHub lets one download it.
func (a *GitHubApp) PEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "RSA " + "PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(a.Key)})
}

// Handles reports whether a path is one of the app's, and not about the files in the repository.
func (a *GitHubApp) Handles(path string) bool {
	_, rest, _ := strings.Cut(path, "/repos/octo/hello/")
	return strings.Contains(path, "/app/") || strings.HasPrefix(rest, "installation") || strings.HasPrefix(rest, "collaborators/") || strings.HasPrefix(rest, "issues/")
}

// Valid reports whether the request has a token with the permission.
func (a *GitHubApp) Valid(r *http.Request, permission string) bool {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if _, password, ok := r.BasicAuth(); ok {
		token = password
	}
	for _, t := range a.Tokens {
		if t.Token == token && time.Now().Before(t.Expires) && (permission == "metadata" || t.Permissions[permission] == "write") {
			return true
		}
	}
	return false
}

func (a *GitHubApp) validJWT(r *http.Request) bool {
	parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
	if len(parts) != 3 {
		return false
	}
	signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(&a.Key.PublicKey, crypto.SHA256, sum[:], signature) != nil {
		return false
	}
	var claims struct {
		Iss      string
		Iat, Exp int64
	}
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	now := time.Now().Unix()
	return json.Unmarshal(payload, &claims) == nil && claims.Iss == a.ClientID && claims.Iat <= now && claims.Exp > now && claims.Exp <= now+600
}

func (a *GitHubApp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.Lock()
	defer a.Unlock()
	_, path, _ := strings.Cut(r.URL.Path, "/repos/octo/hello/")
	a.Requests = append(a.Requests, r.Method+" "+r.URL.Path)
	if a.Before != nil && a.Before(w, r) {
		return
	}
	answer := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	fail := func(status int) { answer(status, map[string]string{"message": http.StatusText(status)}) }
	user, isUser := strings.CutPrefix(path, "collaborators/")
	issue, isIssue := strings.CutPrefix(path, "issues/")
	issue = strings.TrimSuffix(issue, "/comments")
	switch {
	case path == "installation":
		if !a.validJWT(r) {
			fail(http.StatusUnauthorized)
		} else if !a.Installed {
			fail(http.StatusNotFound)
		} else {
			answer(http.StatusOK, map[string]any{"id": 7, "app_slug": "terra"})
		}
	case strings.HasSuffix(r.URL.Path, "/app/installations/7/access_tokens") && r.Method == http.MethodPost:
		if !a.validJWT(r) {
			fail(http.StatusUnauthorized)
			return
		}
		var body struct {
			Repositories []string
			Permissions  map[string]string
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Repositories) != 1 || body.Repositories[0] != "hello" {
			fail(http.StatusUnprocessableEntity)
			return
		}
		t := GitHubToken{fmt.Sprintf("installation-token-%d", len(a.Tokens)+1), body.Repositories, body.Permissions, time.Now().Add(a.Lifetime)}
		a.Tokens = append(a.Tokens, t)
		answer(http.StatusCreated, map[string]any{"token": t.Token, "expires_at": t.Expires.UTC().Format(time.RFC3339), "permissions": t.Permissions})
	case isUser:
		login := strings.TrimSuffix(user, "/permission")
		permission := a.Permissions[login]
		if permission == "" {
			permission = "none"
		}
		if !a.Valid(r, "metadata") {
			fail(http.StatusUnauthorized)
			return
		}
		answer(http.StatusOK, map[string]any{"permission": permission, "role_name": permission, "user": map[string]any{"id": len(login), "login": login}})
	case isIssue && !a.Valid(r, "issues"):
		fail(http.StatusUnauthorized)
	case isIssue && r.Method == http.MethodGet:
		since, _ := time.Parse(time.RFC3339, r.URL.Query().Get("since"))
		var perPage, page int
		_, _ = fmt.Sscan(r.URL.Query().Get("per_page"), &perPage)
		_, _ = fmt.Sscan(r.URL.Query().Get("page"), &page)
		found := []any{}
		for _, c := range a.Comments {
			if c.Issue == issue && !c.Created.Before(since) {
				found = append(found, map[string]any{"body": c.Body, "user": map[string]any{"login": c.Login, "type": "Bot"}})
			}
		}
		from := min((page-1)*perPage, len(found))
		answer(http.StatusOK, found[from:min(from+perPage, len(found))])
	case isIssue && r.Method == http.MethodPost:
		var body struct{ Body string }
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(bytes.TrimSpace([]byte(body.Body))) == 0 || len([]rune(body.Body)) > 65536 {
			fail(http.StatusUnprocessableEntity)
			return
		}
		a.Comments = append(a.Comments, GitHubComment{issue, body.Body, "terra[bot]", time.Now()})
		if a.LoseAnswers > 0 {
			a.LoseAnswers--
			panic(http.ErrAbortHandler)
		}
		answer(http.StatusCreated, map[string]any{"id": len(a.Comments)})
	default:
		fail(http.StatusNotFound)
	}
}
