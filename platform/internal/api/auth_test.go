package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/auth"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
)

// codeProvider is a second way to log in, shaped like OpenID Connect: the client hands over a code, and
// the user needs no password.
type codeProvider struct{ st *store.Store }

func (p codeProvider) Authenticate(ctx context.Context, body json.RawMessage) (store.User, error) {
	var req struct{ Code string }
	if err := json.Unmarshal(body, &req); err != nil {
		return store.User{}, auth.ErrMalformed
	}
	name, ok := strings.CutPrefix(req.Code, "code-for-")
	if !ok {
		return store.User{}, auth.ErrRefused
	}
	return p.st.User(ctx, name)
}

// postCode logs in with codeProvider. Not through specClient: openapi.yaml describes only real providers.
func (e env) postCode(t *testing.T, code string) (status int, token string) {
	t.Helper()
	resp, err := http.Post(e.srv.URL+"/login/code", "application/json", strings.NewReader(`{"code":"`+code+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct{ Token string }
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body.Token
}

// loginByCode returns a session token.
func (e env) loginByCode(t *testing.T, name string) string {
	t.Helper()
	status, token := e.postCode(t, "code-for-"+name)
	if status != http.StatusOK {
		t.Fatalf("login: %d", status)
	}
	return token
}

func (e env) addUser(t *testing.T, name string, admin bool) (password string) {
	t.Helper()
	password, hash, err := auth.GeneratePassword()
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.AddUser(context.Background(), name, hash, admin); err != nil {
		t.Fatal(err)
	}
	return password
}

func (e env) status(t *testing.T, token string) int {
	t.Helper()
	code, _ := e.do(t, http.MethodGet, "/whoami", token, nil)
	return code
}

func TestPasswordLogin(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	password := e.addUser(t, "carol", true)

	code, in := e.do(t, http.MethodPost, "/login/password", "", map[string]string{"name": "  Carol ", "password": password})
	g.Expect(code).To(Equal(http.StatusOK), "%v", in)
	g.Expect(in).To(HaveKeyWithValue("name", "carol"))
	session := in["token"].(string)
	code, _ = e.do(t, http.MethodPost, "/login/password", "", map[string]string{"name": "carol", "password": password, "previous_token": session})
	g.Expect(code).To(Equal(http.StatusOK), "again in the same browser")
	_, me := e.do(t, http.MethodGet, "/whoami", session, nil)
	g.Expect(me).To(And(HaveKeyWithValue("name", "carol"), HaveKeyWithValue("admin", true)))

	// A wrong password, an unknown user, a user without a password and an impossible name look the same.
	_, err := e.st.Pool().Exec(context.Background(), `INSERT INTO users (name) VALUES ('old')`)
	g.Expect(err).NotTo(HaveOccurred())
	for _, name := range []string{"carol", "nobody", "old", "not a name\x00"} {
		code, body := e.do(t, http.MethodPost, "/login/password", "", map[string]string{"name": name, "password": "wrong"})
		g.Expect(code).To(Equal(http.StatusUnauthorized), name)
		g.Expect(body).To(Equal(map[string]any{"error": "wrong user name or password"}), name)
	}
	g.Expect(e.st.DisableUser(context.Background(), "carol")).To(Succeed())
	code, body := e.do(t, http.MethodPost, "/login/password", "", map[string]string{"name": "carol", "password": password})
	g.Expect(code).To(Equal(http.StatusUnauthorized), "disabled")
	g.Expect(body).To(Equal(map[string]any{"error": "wrong user name or password"}), "disabled")

	// Logging in by name alone is gone.
	code, _ = e.do(t, http.MethodPost, "/login/password", "", `{"name":"alice"}`)
	g.Expect(code).To(Equal(http.StatusUnauthorized), "no password")
	resp, err := http.Post(e.srv.URL+"/login", "application/json", strings.NewReader(`{"name":"alice"}`))
	g.Expect(err).NotTo(HaveOccurred())
	resp.Body.Close()
	g.Expect(resp.StatusCode).To(Equal(http.StatusUnauthorized), "the old route")
	code, _ = e.do(t, http.MethodPost, "/login/password", "", `{"name":1}`)
	g.Expect(code).To(Equal(http.StatusBadRequest), "malformed")
}

func TestLoginIsThrottledAlikeForAllNames(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 10*time.Millisecond)
	attempts := func(t *testing.T, path, token string, body any, refused int) {
		g := NewWithT(t)
		var codes []int
		for range 6 {
			code, _ := e.do(t, http.MethodPost, path, token, body)
			codes = append(codes, code)
		}
		g.Expect(codes[:5]).To(HaveEach(refused))
		g.Expect(codes[5]).To(Equal(http.StatusTooManyRequests))
	}
	for _, name := range []string{"alice", "nobody"} {
		t.Run(name, func(t *testing.T) {
			attempts(t, "/login/password", "", map[string]string{"name": name, "password": "wrong"}, http.StatusUnauthorized)
		})
	}
	t.Run("changing the password", func(t *testing.T) {
		attempts(t, "/password", e.loginByCode(t, "alice"), map[string]string{"current_password": "wrong", "new_password": "a new long password"}, http.StatusForbidden)
	})
}

// The interface is enough for another way to log in: sessions, tokens and disabling work as with passwords.
func TestSecondProvider(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	session := e.loginByCode(t, "alice")
	g.Expect(e.status(t, session)).To(Equal(http.StatusOK))
	code, _ := e.postCode(t, "stolen")
	g.Expect(code).To(Equal(http.StatusUnauthorized), "refused code")
	code, _ = e.do(t, http.MethodPost, "/login/none", "", `{}`)
	g.Expect(code).To(Equal(http.StatusNotFound), "unknown provider")
	g.Expect(e.st.DisableUser(context.Background(), "alice")).To(Succeed())
	g.Expect(e.status(t, session)).To(Equal(http.StatusUnauthorized), "session of a disabled user")
	code, _ = e.postCode(t, "code-for-alice")
	g.Expect(code).To(Equal(http.StatusUnauthorized), "login of a disabled user")
}

func TestSessionsEnd(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	ctx := context.Background()
	password := e.addUser(t, "carol", false)

	one, two := e.loginByCode(t, "carol"), e.loginByCode(t, "carol")
	code, _ := e.do(t, http.MethodPost, "/logout", one, nil)
	g.Expect(code).To(Equal(http.StatusNoContent))
	g.Expect(e.status(t, one)).To(Equal(http.StatusUnauthorized), "after logout")
	g.Expect(e.status(t, two)).To(Equal(http.StatusOK), "the other session")

	change := func(current, next string) int {
		code, _ := e.do(t, http.MethodPost, "/password", two, map[string]string{"current_password": current, "new_password": next})
		return code
	}
	g.Expect(change("wrong", "a new long password")).To(Equal(http.StatusForbidden))
	g.Expect(change(password, "too short")).To(Equal(http.StatusBadRequest))
	g.Expect(e.status(t, two)).To(Equal(http.StatusOK), "after refused changes")
	g.Expect(change(password, "a new long password")).To(Equal(http.StatusNoContent))
	g.Expect(e.status(t, two)).To(Equal(http.StatusUnauthorized), "after a password change")
	for pw, want := range map[string]int{password: http.StatusUnauthorized, "a new long password": http.StatusOK} {
		code, _ := e.do(t, http.MethodPost, "/login/password", "", map[string]string{"name": "carol", "password": pw})
		g.Expect(code).To(Equal(want))
	}

	// Enabling a user again brings nothing back.
	three := e.loginByCode(t, "carol")
	_, tok := e.do(t, http.MethodPost, "/tokens", three, `{"name":"laptop"}`)
	g.Expect(e.st.DisableUser(ctx, "carol")).To(Succeed())
	g.Expect(e.st.EnableUser(ctx, "carol")).To(Succeed())
	g.Expect(e.status(t, three)).To(Equal(http.StatusUnauthorized), "session after disable and enable")
	g.Expect(e.status(t, tok["token"].(string))).To(Equal(http.StatusUnauthorized), "API token after disable and enable")

	four := e.loginByCode(t, "carol")
	_, err := e.st.Pool().Exec(ctx, `UPDATE web_sessions SET expires_at = now()`)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(e.status(t, four)).To(Equal(http.StatusUnauthorized), "expired session")
}

func TestAPITokens(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	session := e.loginByCode(t, "alice")
	code, made := e.do(t, http.MethodPost, "/tokens", session, `{"name":" laptop ","expires_in_hours":24}`)
	g.Expect(code).To(Equal(http.StatusCreated), "%v", made)
	g.Expect(made).To(And(HaveKeyWithValue("name", "laptop"), HaveKey("expires_at"), Not(HaveKey("last_used_at"))))
	token := made["token"].(string)
	g.Expect(e.status(t, token)).To(Equal(http.StatusOK))

	_, list := e.do(t, http.MethodGet, "/tokens", session, nil)
	g.Expect(list["tokens"]).To(HaveLen(2), "with the one from newEnv")
	newest := list["tokens"].([]any)[0].(map[string]any)
	g.Expect(newest).To(And(HaveKeyWithValue("id", made["id"]), HaveKey("last_used_at"), Not(HaveKey("token"))))
	var stored int
	g.Expect(e.st.Pool().QueryRow(context.Background(),
		`SELECT count(*) FROM api_tokens t WHERE position($1 in t::text) > 0`, token).Scan(&stored)).To(Succeed())
	g.Expect(stored).To(BeZero(), "the token itself is in the database")

	// An API token cannot manage tokens, sessions or the password.
	for _, rt := range []string{"GET /tokens", "POST /tokens", "DELETE /tokens/" + made["id"].(string), "POST /logout", "POST /password"} {
		method, path, _ := strings.Cut(rt, " ")
		code, _ := e.do(t, method, path, token, nil)
		g.Expect(code).To(Equal(http.StatusForbidden), rt)
	}

	code, _ = e.do(t, http.MethodDelete, "/tokens/"+made["id"].(string), e.loginByCode(t, "bob"), nil)
	g.Expect(code).To(Equal(http.StatusNotFound), "another user's token")
	g.Expect(e.status(t, token)).To(Equal(http.StatusOK))
	code, _ = e.do(t, http.MethodDelete, "/tokens/"+made["id"].(string), session, nil)
	g.Expect(code).To(Equal(http.StatusNoContent))
	g.Expect(e.status(t, token)).To(Equal(http.StatusUnauthorized), "revoked")

	_, made = e.do(t, http.MethodPost, "/tokens", session, `{"name":"short","expires_in_hours":1}`)
	_, err := e.st.Pool().Exec(context.Background(), `UPDATE api_tokens SET expires_at = now() WHERE name = 'short'`)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(e.status(t, made["token"].(string))).To(Equal(http.StatusUnauthorized), "expired")

	for _, body := range []string{`{"name":" "}`, `{"name":"` + strings.Repeat("x", 101) + `"}`, `{"name":"x","expires_in_hours":0}`} {
		code, _ := e.do(t, http.MethodPost, "/tokens", session, body)
		g.Expect(code).To(Equal(http.StatusBadRequest), body)
	}
}

func TestOpenStreamEndsWhenTheTokenIsRevoked(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	e := newEnv(t, 10*time.Millisecond)
	id := testutil.CreateRun(t, e.st, testutil.Spec("claude-code"))
	g.Expect(id).NotTo(Equal(uuid.Nil))
	ch := e.openStream(t, context.Background(), "/runs/"+id.String()+"/events", "")
	g.Expect(e.st.DisableUser(context.Background(), "alice")).To(Succeed())
	g.Eventually(ch, 5*time.Second).Should(BeClosed())
}

func TestLoginOrigin(t *testing.T) {
	t.Parallel()
	e := newEnv(t, 10*time.Millisecond)
	for name, tc := range map[string]struct {
		host    string
		headers map[string]string
		want    int
	}{
		"curl":                     {"", nil, http.StatusOK}, // Host is 127.0.0.1:<port>
		"web UI for localhost":     {"server:8080", map[string]string{"X-Forwarded-Host": "localhost:3000"}, http.StatusOK},
		"web UI for IPv6 loopback": {"server:8080", map[string]string{"X-Forwarded-Host": "[::1]:3000"}, http.StatusOK},
		"web UI for another host":  {"server:8080", map[string]string{"X-Forwarded-Host": "host.example:3000"}, http.StatusForbidden},
		"another host":             {"192.168.1.10:8080", nil, http.StatusForbidden},
		"own page":                 {"localhost:8080", map[string]string{"Origin": "http://localhost:8080"}, http.StatusOK},
		"another site":             {"localhost:8080", map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		"another port":             {"localhost:8080", map[string]string{"Origin": "http://localhost:9999", "Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		"DNS rebinding":            {"evil.example:8080", map[string]string{"Origin": "http://evil.example:8080", "X-Forwarded-Host": "localhost"}, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			g := NewWithT(t)
			req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/login/code", strings.NewReader(`{"code":"code-for-alice"}`))
			if tc.host != "" {
				req.Host = tc.host
			}
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			client := http.DefaultClient
			if tc.want == http.StatusForbidden { // openapi.yaml does not know the code
				client = specClient(t)
			}
			resp, err := client.Do(req)
			g.Expect(err).NotTo(HaveOccurred())
			resp.Body.Close()
			g.Expect(resp.StatusCode).To(Equal(tc.want))
		})
	}
}
