package store_test

import (
	"context"
	"testing"

	. "github.com/onsi/gomega"

	"terrarium/internal/testutil"
)

func TestMain(m *testing.M) { testutil.Main(m) }

func TestMigrateIsIdempotent(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	applied, err := st.Migrate(context.Background())
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(applied).To(BeEmpty(), "re-migrate applied migrations")
}
