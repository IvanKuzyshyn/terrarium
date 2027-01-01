package store_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	. "github.com/onsi/gomega"

	"terrarium/internal/run"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
)

func followUp(t *testing.T, st *store.Store, of uuid.UUID) store.Run {
	t.Helper()
	n := newRun("alice", "", "h")
	n.FollowUpOf = &of
	r, err := st.CreateRun(context.Background(), n)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The gateway lets a follow-up push to this branch, so it must come from what the platform saw.
func TestFollowUpInheritsThePublishedBranch(t *testing.T) {
	st, ctx := testutil.NewStore(t), context.Background()
	branchOf := func(t *testing.T, of uuid.UUID) string {
		t.Helper()
		r := followUp(t, st, of)
		NewWithT(t).Expect(r.FollowUp).To(HaveField("Of", of))
		NewWithT(t).Expect(mustRun(t, st, r.ID).FollowUp).To(Equal(r.FollowUp))
		return r.FollowUp.Branch
	}
	push := func(t *testing.T, id uuid.UUID, decision string, refs ...string) {
		t.Helper()
		err := st.AppendRunEvent(ctx, id, store.EventEgress, map[string]any{"via": "github", "decision": decision, "refs": refs})
		NewWithT(t).Expect(err).NotTo(HaveOccurred())
	}

	t.Run("none", func(t *testing.T) {
		id := createRun(t, st, run.StatusFailed)
		push(t, id, "denied", "refs/heads/main")
		NewWithT(t).Expect(branchOf(t, id)).To(BeEmpty())
	})
	t.Run("pushed last", func(t *testing.T) {
		g := NewWithT(t)
		id := createRun(t, st, run.StatusNeedsInput)
		own := run.BranchPrefix(id.String())
		push(t, id, "allowed", "refs/heads/"+own+"a")
		push(t, id, "allowed", "refs/heads/"+own+"b", "refs/heads/"+own+"c")
		push(t, id, "denied", "refs/heads/main")
		// The agent's own output cannot look like an egress event, which has another kind.
		err := st.AppendRunEvent(ctx, id, store.EventHarness, map[string]any{"via": "github", "decision": "allowed", "refs": []string{"refs/heads/main"}})
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(branchOf(t, id)).To(Equal(own + "c"))
	})
	t.Run("of the checked pull request", func(t *testing.T) {
		g := NewWithT(t)
		id := createRun(t, st, run.StatusRunning)
		own := run.BranchPrefix(id.String())
		push(t, id, "allowed", "refs/heads/"+own+"later")
		_, err := st.FinishRun(ctx, id, run.Result{Status: run.StatusSucceeded, Summary: "s",
			PullRequest: &run.PullRequest{Number: 1, CheckedCommit: "abc", CheckedBranch: own + "pr"}}, "")
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(branchOf(t, id)).To(Equal(own + "pr"))
	})
	t.Run("along a chain", func(t *testing.T) {
		g := NewWithT(t)
		first := createRun(t, st, run.StatusSucceeded)
		branch := run.BranchPrefix(first.String()) + "fix"
		push(t, first, "allowed", "refs/heads/"+branch)
		second := followUp(t, st, first)
		g.Expect(branchOf(t, second.ID)).To(Equal(branch), "a run that pushed nothing passes it on")
		push(t, second.ID, "allowed", "refs/heads/"+run.BranchPrefix(second.ID.String())+"own")
		g.Expect(branchOf(t, second.ID)).To(Equal(run.BranchPrefix(second.ID.String()) + "own"))
	})
	t.Run("with a name that is not safe in instructions", func(t *testing.T) {
		id := createRun(t, st, run.StatusSucceeded)
		push(t, id, "allowed", "refs/heads/"+run.BranchPrefix(id.String())+"x`$(id)`")
		NewWithT(t).Expect(branchOf(t, id)).To(BeEmpty())
	})
}

func TestFollowUps(t *testing.T) {
	g, st, ctx := NewWithT(t), testutil.NewStore(t), context.Background()
	id := createRun(t, st, run.StatusSucceeded)
	g.Expect(mustRun(t, st, id).FollowUp).To(BeNil())
	g.Expect(st.FollowUps(ctx, id)).To(BeEmpty())
	a, b := followUp(t, st, id), followUp(t, st, id)
	g.Expect(st.FollowUps(ctx, id)).To(Equal([]uuid.UUID{a.ID, b.ID}))

	g.Expect(st.SetInherited(ctx, a.ID, run.InheritedResult, "the snapshot has expired", "starts clean")).To(Succeed())
	g.Expect(st.SetInherited(ctx, a.ID, run.InheritedConversation, "", "again")).To(Succeed(), "a repeated activity")
	g.Expect(mustRun(t, st, a.ID).FollowUp).To(HaveValue(Equal(run.FollowUp{
		Of: id, Inherited: run.InheritedResult, Reason: "the snapshot has expired"})))
	events, err := st.RunEvents(ctx, a.ID, 0, store.EventSystem, 10)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(events).To(HaveLen(1), "only what was recorded is announced")
}
