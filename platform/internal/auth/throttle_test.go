package auth

import (
	"fmt"
	"hash/maphash"
	"testing"
	"testing/synctest"
	"time"

	. "github.com/onsi/gomega"
)

func TestFailuresSlowDown(t *testing.T) {
	g := NewWithT(t)
	f := &failures{seed: maphash.MakeSeed()}
	now := time.Now()
	for i := range freeAttempts {
		g.Expect(f.add("alice", now)).To(BeZero(), "free attempt %d", i+1)
	}
	for _, want := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60} {
		g.Expect(f.add("alice", now)).To(Equal(want * time.Second))
		now = now.Add(want * time.Second)
		g.Expect(f.add("alice", now)).To(BeZero(), "after waiting")
	}
	g.Expect(f.add("bob", now)).To(BeZero(), "another user")

	now = now.Add(maxDelay + forgetAfter + time.Second)
	for range freeAttempts {
		g.Expect(f.add("alice", now)).To(BeZero(), "after a long pause")
	}
	f.reset("alice")
	g.Expect(f.add("alice", now)).To(BeZero(), "after a success")
}

// Hashing takes seconds on a busy machine.
func TestWaitStartsWhenTheAttemptHasEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := NewWithT(t)
		l := newLane()
		slow := func() error { time.Sleep(3 * time.Second); return ErrRefused }
		for range freeAttempts {
			g.Expect(l.attempt(t.Context(), "alice", slow)).To(MatchError(ErrRefused))
		}
		g.Expect(l.attempt(t.Context(), "alice", slow)).To(Equal(&ThrottledError{time.Second}))
		time.Sleep(time.Second)
		g.Expect(l.attempt(t.Context(), "alice", slow)).To(MatchError(ErrRefused), "after waiting")
		g.Expect(l.attempt(t.Context(), "alice", slow)).To(Equal(&ThrottledError{2 * time.Second}))
	})
}

func TestUndoneAttemptsDoNotCount(t *testing.T) {
	g := NewWithT(t)
	f := &failures{seed: maphash.MakeSeed()}
	for range 3 * freeAttempts {
		g.Expect(f.add("alice", time.Now())).To(BeZero())
		f.undo("alice")
	}
}

// Made-up names take no memory: they only share the buckets.
func TestManyNamesShareTheBuckets(t *testing.T) {
	f := &failures{seed: maphash.MakeSeed()}
	n := testing.AllocsPerRun(1000, func() { f.add("name", time.Now()) })
	for i := range 100_000 {
		f.add(fmt.Sprint(i), time.Now())
	}
	NewWithT(t).Expect(n).To(BeZero())
}
