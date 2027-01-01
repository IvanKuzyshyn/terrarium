package config

import (
	"testing"

	. "github.com/onsi/gomega"
)

func TestUserDailyLimit(t *testing.T) {
	g := NewWithT(t)
	t.Setenv("DATABASE_URL", "x")
	cfg, err := Load[Server]()
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(cfg.UserDailyLimit).To(Equal(USD(10)))
	for _, bad := range []string{"0", "-1", "NaN", "Inf", "$10", "ten"} {
		t.Setenv("TERRARIUM_USER_DAILY_LIMIT_USD", bad)
		_, err := Load[Server]()
		g.Expect(err).To(MatchError(ContainSubstring("not an amount in dollars")), bad)
	}
	t.Setenv("TERRARIUM_USER_DAILY_LIMIT_USD", "2.5")
	worker, err := Load[Worker]()
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(worker).To(And(HaveField("UserDailyLimit", USD(2.5)), HaveField("MaxRuns", 2)))
}
