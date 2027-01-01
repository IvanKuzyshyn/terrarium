package credentials

import (
	"strings"
	"testing"

	. "github.com/onsi/gomega"
)

func TestSecretFromBearer(t *testing.T) {
	secret := NewSecret()
	cases := []struct {
		name   string
		header string
		ok     bool
	}{
		{"placeholder", "Bearer " + Placeholder(secret), true},
		{"no bearer prefix", Placeholder(secret), false},
		{"no placeholder prefix", "Bearer " + secret, false},
		{"short secret", "Bearer " + placeholderPrefix + "abc", false},
		{"not hex", "Bearer " + placeholderPrefix + strings.Repeat("z", 64), false},
		{"real-looking key", "Bearer sk-ant-api03-abcdef", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := NewWithT(t)
			got, ok := SecretFromBearer(c.header)
			g.Expect(ok).To(Equal(c.ok))
			if ok {
				g.Expect(got).To(Equal(secret))
			}
		})
	}
}
