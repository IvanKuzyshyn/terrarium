package run

import (
	"testing"

	. "github.com/onsi/gomega"
)

func TestRepos(t *testing.T) {
	g := NewWithT(t)
	var r Repos
	g.Expect(r.UnmarshalText([]byte(""))).To(Succeed())
	g.Expect(r.Allows("octo/hello")).To(BeFalse(), "an empty list allows nothing")
	g.Expect(r.Allows("")).To(BeFalse())

	g.Expect(r.UnmarshalText([]byte("octo/hello, acme/web.js,"))).To(Succeed())
	g.Expect(r).To(Equal(Repos{"octo/hello", "acme/web.js"}))
	g.Expect(r.Allows("Octo/Hello")).To(BeTrue())
	for _, repo := range []string{"", "octo/hello2", "octo/hell", "acme/webxjs", "octo"} {
		g.Expect(r.Allows(repo)).To(BeFalse(), repo)
	}

	for _, bad := range []string{"octo", "octo/*", "https://github.com/octo/hello", "octo/hello.git", "octo/..", "octo/.", "octo/hello acme/web"} {
		g.Expect(r.UnmarshalText([]byte("octo/hello,"+bad))).To(MatchError(ContainSubstring(bad)), bad)
	}
}
