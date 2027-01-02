package store_test

import (
	"os"
	"testing"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/testutil"
)

// Runs from before sandbox files have "preset" in their spec.
func TestSandboxFilesMigrationKeepsOldRuns(t *testing.T) {
	t.Parallel()
	g := NewWithT(t)
	st := testutil.NewStore(t)
	id := uuid.New()
	_, err := st.Pool().Exec(t.Context(), `INSERT INTO runs (id, owner, name, prompt, spec, request_hash) VALUES ($1, 'alice', 'old', 'hi',
		'{"harness":"codex","preset":"explore","image":"i","network":{"allow":["a.example"]},"limits":{"cost_usd":2}}', 'h')`, id)
	g.Expect(err).NotTo(HaveOccurred())
	migration, err := os.ReadFile("migrations/0015_sandbox_files.sql")
	g.Expect(err).NotTo(HaveOccurred())
	_, err = st.Pool().Exec(t.Context(), `ALTER TABLE runs DROP COLUMN setup_command, DROP COLUMN setup_stdout_offset, DROP COLUMN setup_stderr_offset`)
	g.Expect(err).NotTo(HaveOccurred())
	_, err = st.Pool().Exec(t.Context(), string(migration))
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(testutil.MustRun(t, st, id).Spec).To(And(HaveField("Sandbox", "explore"), HaveField("Setup", BeEmpty()),
		HaveField("Network.Allow", []string{"a.example"}), HaveField("Limits.CostUSD", 2.0)))
}
