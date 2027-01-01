package main

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"testing"

	. "github.com/onsi/gomega"

	"terrarium/internal/auth"
	"terrarium/internal/testutil"
)

func TestMain(m *testing.M) { testutil.Main(m) }

func TestUsers(t *testing.T) {
	g := NewWithT(t)
	st := testutil.NewStore(t)
	ctx := context.Background()
	t.Setenv("DATABASE_URL", st.Pool().Config().ConnString())
	// As the migration leaves a user from before there were passwords.
	_, err := st.Pool().Exec(ctx, `INSERT INTO users (name) VALUES ('old')`)
	g.Expect(err).NotTo(HaveOccurred())

	users := func(args ...string) (string, error) {
		var out bytes.Buffer
		cmd := rootCmd()
		cmd.SetOut(&out)
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs(append([]string{"users"}, args...))
		err := cmd.ExecuteContext(ctx)
		return out.String(), err
	}
	canLogIn := func(name, output string) bool {
		m := regexp.MustCompile(`Password: (\S+)`).FindStringSubmatch(output)
		g.Expect(m).NotTo(BeNil(), output)
		p, err := auth.NewPassword(st)
		g.Expect(err).NotTo(HaveOccurred())
		body, _ := json.Marshal(map[string]string{"name": name, "password": m[1]})
		_, err = p.Authenticate(ctx, body)
		return err == nil
	}

	out, err := users("check")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(out).To(And(ContainSubstring("There is no admin yet"), ContainSubstring("their runs: old")))

	added, err := users("add", "--admin", "Root")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(canLogIn("root", added)).To(BeTrue())
	g.Expect(users("check")).To(BeEmpty())

	out, err = users("add", "old")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(canLogIn("old", out)).To(BeTrue(), "a user from before there were passwords")
	_, err = users("add", "root")
	g.Expect(err).To(MatchError(ContainSubstring("already exists")))
	_, err = users("add", "no spaces")
	g.Expect(err).To(HaveOccurred())

	out, err = users("reset-password", "root")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(canLogIn("root", added)).To(BeFalse(), "the previous password")
	g.Expect(canLogIn("root", out)).To(BeTrue())

	_, err = users("disable", "root")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(canLogIn("root", out)).To(BeFalse(), "disabled")
	g.Expect(users("list")).To(And(MatchRegexp(`root +admin +disabled`), MatchRegexp(`old +user +active`)))
	_, err = users("enable", "root")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(canLogIn("root", out)).To(BeTrue(), "enabled")
	for _, cmd := range []string{"reset-password", "disable", "enable"} {
		_, err := users(cmd, "nobody")
		g.Expect(err).To(MatchError(ContainSubstring("no user")), cmd)
	}
}
