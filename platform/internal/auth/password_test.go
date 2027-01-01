package auth_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	. "github.com/onsi/gomega"

	"terrarium/internal/auth"
	"terrarium/internal/credentials"
	"terrarium/internal/store"
	"terrarium/internal/testutil"
)

func TestMain(m *testing.M) { testutil.Main(m) }

func TestHashPassword(t *testing.T) {
	g := NewWithT(t)
	one, err := auth.HashPassword("correct horse battery")
	g.Expect(err).NotTo(HaveOccurred())
	two, err := auth.HashPassword("correct horse battery")
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(one).To(HavePrefix("$argon2id$v=19$m=65536,t=3,p=4$"))
	g.Expect(one).NotTo(Equal(two), "salted")
	for _, bad := range []string{"", strings.Repeat("ü", 14), strings.Repeat("x", 1025)} {
		_, err := auth.HashPassword(bad)
		g.Expect(err).To(BeAssignableToTypeOf(&auth.PasswordError{}), "%.20q", bad)
	}
}

// setup returns the provider and alice's password.
func setup(t *testing.T) (*auth.Password, *store.Store, string) {
	t.Helper()
	st := testutil.NewStore(t)
	p, err := auth.NewPassword(st)
	if err != nil {
		t.Fatal(err)
	}
	password, hash, err := auth.GeneratePassword()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AddUser(context.Background(), "alice", hash, false); err != nil {
		t.Fatal(err)
	}
	return p, st, password
}

func login(p *auth.Password, name, password, previous string) error {
	body, _ := json.Marshal(map[string]string{"name": name, "password": password, "previous_token": previous})
	_, err := p.Authenticate(context.Background(), body)
	return err
}

func TestUnknownUsersTakeAsLongAsKnownOnes(t *testing.T) {
	g := NewWithT(t)
	_, st, _ := setup(t)
	known, unknown := time.Hour, time.Hour
	attempt := func(p *auth.Password, name string, fastest *time.Duration) {
		start := time.Now()
		g.Expect(login(p, name, "wrong", "")).To(MatchError(auth.ErrRefused))
		*fastest = min(*fastest, time.Since(start))
	}
	// Other processes can slow down an attempt many times over, and start or stop doing so between two
	// attempts. So the users take turns, and a difference has to last. Without the dummy hash it does: an
	// unknown user takes about a hundredth of the time.
	for range 5 {
		p, err := auth.NewPassword(st) // has counted no failures yet
		g.Expect(err).NotTo(HaveOccurred())
		for range 5 {
			attempt(p, "alice", &known)
			attempt(p, "nobody", &unknown)
		}
		if (unknown - known).Abs() <= known/2 {
			return
		}
	}
	t.Errorf("a known user takes %s, an unknown one %s", known, unknown)
}

func TestFailuresElsewhereDoNotLockOutAKnownBrowser(t *testing.T) {
	g := NewWithT(t)
	p, st, password := setup(t)
	ctx := context.Background()
	alice, err := st.User(ctx, "alice")
	g.Expect(err).NotTo(HaveOccurred())
	_, err = st.CreateSession(ctx, alice, credentials.Hash("trs_old"), time.Hour)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(st.EndSession(ctx, credentials.Hash("trs_old"))).To(Succeed())

	var throttled *auth.ThrottledError
	for range 5 {
		g.Expect(login(p, "alice", "wrong", "")).To(MatchError(auth.ErrRefused))
	}
	g.Expect(errors.As(login(p, "alice", password, ""), &throttled)).To(BeTrue(), "an unknown browser waits")
	g.Expect(errors.As(login(p, "alice", password, "trs_made_up"), &throttled)).To(BeTrue(), "a made-up token does not help")
	g.Expect(login(p, "alice", password, "trs_old")).To(Succeed(), "a browser that had a session")

	// The token is no way around the limit, and none for other users.
	for range 5 {
		g.Expect(login(p, "alice", "wrong", "trs_old")).To(MatchError(auth.ErrRefused))
	}
	g.Expect(errors.As(login(p, "alice", password, "trs_old"), &throttled)).To(BeTrue())
}

func TestParallelLoginsAreBounded(t *testing.T) {
	g := NewWithT(t)
	p, _, _ := setup(t)
	count := func(name func(i int) string) (refused, throttled int) {
		var mu sync.Mutex
		var wg sync.WaitGroup
		for i := range 200 {
			wg.Go(func() {
				err := login(p, name(i), "wrong", "")
				mu.Lock()
				defer mu.Unlock()
				var te *auth.ThrottledError
				switch {
				case errors.Is(err, auth.ErrRefused):
					refused++
				case errors.As(err, &te):
					throttled++
				default:
					t.Errorf("unexpected: %v", err)
				}
			})
		}
		wg.Wait()
		return refused, throttled
	}
	refused, _ := count(func(int) string { return "alice" })
	g.Expect(refused).To(BeNumerically("<=", 7), "guesses at one password in a burst")
	_, throttled := count(func(i int) string { return fmt.Sprintf("user%d", i) })
	g.Expect(throttled).To(BeNumerically(">", 0), "made-up names must not queue without end")
}

func TestChangeThatRacesWithALoginEndsItsSession(t *testing.T) {
	g := NewWithT(t)
	p, st, password := setup(t)
	ctx := context.Background()
	body, _ := json.Marshal(map[string]string{"name": "alice", "password": password})
	user, err := p.Authenticate(ctx, body)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(p.Change(ctx, "alice", password, "a new long password")).To(Succeed())
	_, err = st.CreateSession(ctx, user, credentials.Hash("trs_late"), time.Hour)
	g.Expect(err).NotTo(HaveOccurred())
	_, err = st.UserBySession(ctx, credentials.Hash("trs_late"))
	g.Expect(err).To(MatchError(store.ErrNotFound))
}
