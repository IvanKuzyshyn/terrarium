package auth

import (
	"context"
	"errors"
	"hash/maphash"
	"sync"
	"time"
)

const (
	freeAttempts = 5
	maxDelay     = time.Minute
	// forgetAfter is how long after the last delay a count of failures starts again.
	forgetAfter = 15 * time.Minute
	// maxQueue bounds the requests waiting for a hash, and with it how long each of them waits.
	maxQueue = 16
)

// A lane slows down repeated failures and checks one password at a time, because each check takes 64 MiB.
type lane struct {
	failures failures
	queue    chan struct{}
	hashing  chan struct{}
}

func newLane() *lane {
	return &lane{
		failures: failures{seed: maphash.MakeSeed()},
		queue:    make(chan struct{}, maxQueue), hashing: make(chan struct{}, 1),
	}
}

// attempt runs check unless key has failed too often. Only ErrRefused counts as a failure.
func (l *lane) attempt(ctx context.Context, key string, check func() error) error {
	if wait := l.failures.add(key, time.Now()); wait > 0 {
		return &ThrottledError{wait}
	}
	select {
	case l.queue <- struct{}{}:
		defer func() { <-l.queue }()
	default:
		l.failures.undo(key)
		return &ThrottledError{time.Second}
	}
	select {
	case l.hashing <- struct{}{}:
		defer func() { <-l.hashing }()
	case <-ctx.Done():
		l.failures.undo(key)
		return ctx.Err()
	}
	err := check()
	switch {
	case err == nil:
		l.failures.reset(key)
	case errors.Is(err, ErrRefused):
		// On a busy machine the check can take longer than the wait.
		l.failures.restartWait(key, time.Now())
	default:
		l.failures.undo(key)
	}
	return err
}

// failures counts per key in a fixed number of buckets, so that made-up user names cannot fill the
// memory. Keys that share a bucket slow each other down; the random seed keeps anyone from choosing them.
type failures struct {
	seed    maphash.Seed
	mu      sync.Mutex
	buckets [4096]bucket
}

type bucket struct {
	count int
	next  time.Time // no attempt before this
}

func (f *failures) bucket(key string) *bucket {
	return &f.buckets[maphash.String(f.seed, key)%uint64(len(f.buckets))]
}

// add counts a failure before the attempt is checked, or parallel attempts would all be free. If the
// key has to wait, it returns for how long and counts nothing.
func (f *failures) add(key string, now time.Time) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.bucket(key)
	if wait := b.next.Sub(now); wait > 0 {
		return wait
	}
	if now.Sub(b.next) > forgetAfter {
		b.count = 0
	}
	b.count++
	b.wait(now)
	return 0
}

// restartWait makes the next attempt wait from now on, not from when the last one began.
func (f *failures) restartWait(key string, now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bucket(key).wait(now)
}

func (b *bucket) wait(now time.Time) {
	b.next = now
	if over := b.count - freeAttempts; over >= 0 {
		b.next = now.Add(min(time.Second<<min(over, 10), maxDelay))
	}
}

// undo takes back an attempt that was not checked.
func (f *failures) undo(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.bucket(key)
	b.count = max(b.count-1, 0)
	b.next = time.Now()
}

func (f *failures) reset(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	*f.bucket(key) = bucket{}
}
