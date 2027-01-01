package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/onsi/gomega"
)

func TestStopHook(t *testing.T) {
	g := NewWithT(t)
	path := filepath.Join(t.TempDir(), "result.json")
	hook := func(in string) string {
		var out bytes.Buffer
		cmd := rootCmd(path)
		cmd.SetArgs([]string{"stop-hook"})
		cmd.SetIn(strings.NewReader(in))
		cmd.SetOut(&out)
		g.Expect(cmd.Execute()).To(Succeed())
		return out.String()
	}
	g.Expect(hook(`{"stop_hook_active":false}`)).To(And(ContainSubstring(`"decision":"block"`), ContainSubstring("needs_input")))
	g.Expect(hook(`{"stop_hook_active":true}`)).To(BeEmpty(), "asked only once")
	g.Expect(os.WriteFile(path, []byte("{}"), 0o600)).To(Succeed())
	g.Expect(hook(`{"stop_hook_active":false}`)).To(BeEmpty(), "submitted")
}

func TestSubmit(t *testing.T) {
	g := NewWithT(t)
	path := filepath.Join(t.TempDir(), "sub", "result.json")
	submit := func(in string) (string, error) {
		var out bytes.Buffer
		cmd := rootCmd(path)
		cmd.SetArgs([]string{})
		cmd.SetIn(strings.NewReader(in))
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		err := cmd.Execute()
		return out.String(), err
	}
	const first, second = `{"status":"needs_input","summary":"Which one?"}`, `{"status":"succeeded","summary":"s","pull_request":{"number":12}}`

	t.Setenv("TERRARIUM_REPO", "")
	out, err := submit(second)
	g.Expect(err).To(HaveOccurred())
	g.Expect(out).To(And(ContainSubstring("the result was rejected: pull_request is not possible"), ContainSubstring("submit it again")))
	g.Expect(path).NotTo(BeAnExistingFile())

	out, err = submit(first)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(out).To(ContainSubstring("accepted, status needs_input"))
	_, err = submit("{}")
	g.Expect(err).To(HaveOccurred())
	g.Expect(os.ReadFile(path)).To(BeEquivalentTo(first), "a rejected result does not replace an accepted one")

	t.Setenv("TERRARIUM_REPO", "octo/hello")
	var status int
	var answer string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.Expect(r.URL.Path).To(Equal("/github/check/pulls/12"))
		_, secret, _ := r.BasicAuth()
		g.Expect(secret).To(Equal("run-secret"))
		w.WriteHeader(status)
		fmt.Fprint(w, answer)
	}))
	defer gateway.Close()
	t.Setenv("TERRARIUM_GITHUB_URL", strings.Replace(gateway.URL, "://", "://terrarium:run-secret@", 1)+"/github")
	status, answer = http.StatusUnprocessableEntity, `{"error":"it is not a draft"}`
	out, err = submit(second)
	g.Expect(err).To(HaveOccurred())
	g.Expect(out).To(And(ContainSubstring("the result was rejected: pull request #12: it is not a draft"), ContainSubstring("submit it again")))
	g.Expect(os.ReadFile(path)).To(BeEquivalentTo(first))

	status, answer = http.StatusServiceUnavailable, `{"error":"GitHub's rate limit is reached"}`
	out, err = submit(second)
	g.Expect(err).NotTo(HaveOccurred(), "the worker checks again")
	g.Expect(out).To(And(ContainSubstring("accepted"), ContainSubstring("could not be checked: GitHub's rate limit is reached")))
	g.Expect(os.ReadFile(path)).To(BeEquivalentTo(second))
	g.Expect(os.WriteFile(path, []byte(first), 0o600)).To(Succeed())

	status, answer = http.StatusOK, `{"commit":"abc"}`
	out, err = submit(second)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(out).NotTo(ContainSubstring("could not be checked"))
	g.Expect(os.ReadFile(path)).To(BeEquivalentTo(second))
	g.Expect(out).NotTo(ContainSubstring("run-secret"))
	g.Expect(os.ReadDir(filepath.Dir(path))).To(HaveLen(1), "no temporary files left")

	gateway.Close()
	out, err = submit(second)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(out).To(And(ContainSubstring("could not be checked"), Not(ContainSubstring("run-secret"))))
}
