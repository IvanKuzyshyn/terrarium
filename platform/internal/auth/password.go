package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/alexedwards/argon2id"

	"terrarium/internal/credentials"
	"terrarium/internal/store"
)

const (
	// NIST SP 800-63B-4 asks for 15 characters where a password is the only factor, and for no rules on
	// what they are.
	minPasswordChars = 15
	maxPasswordBytes = 1024
)

// RFC 9106's second recommended option, for hosts that cannot spare 2 GiB per login.
var hashParams = &argon2id.Params{Memory: 64 << 10, Iterations: 3, Parallelism: 4, SaltLength: 16, KeyLength: 32}

// PasswordError says why a new password is not accepted.
type PasswordError struct{ msg string }

func (e *PasswordError) Error() string { return e.msg }

// HashPassword checks a new password and returns what to store for it.
func HashPassword(password string) (string, error) {
	switch {
	case utf8.RuneCountInString(password) < minPasswordChars:
		return "", &PasswordError{fmt.Sprintf("the password must have at least %d characters", minPasswordChars)}
	case len(password) > maxPasswordBytes:
		return "", &PasswordError{fmt.Sprintf("the password must have at most %d bytes", maxPasswordBytes)}
	}
	return argon2id.CreateHash(password, hashParams)
}

// GeneratePassword returns a random password (130 bits) and its hash.
func GeneratePassword() (password, hash string, err error) {
	password = rand.Text()
	hash, err = HashPassword(password)
	return password, hash, err
}

// Password is the login with a user name and a password.
type Password struct {
	store *store.Store
	// Checked in place of a missing hash, so that unknown users take as long as known ones.
	dummyHash string
	// Attempts from browsers that have logged in as the user before are counted and queued apart from
	// all others. Otherwise anyone could lock a user out by failing in their name.
	known, unknown *lane
}

func NewPassword(st *store.Store) (*Password, error) {
	_, dummy, err := GeneratePassword()
	if err != nil {
		return nil, err
	}
	return &Password{store: st, dummyHash: dummy, known: newLane(), unknown: newLane()}, nil
}

func (p *Password) Authenticate(ctx context.Context, body json.RawMessage) (store.User, error) {
	var req struct {
		Name     string `json:"name"`
		Password string `json:"password"`
		// PreviousToken is the last session token this client had, ended or not.
		PreviousToken string `json:"previous_token"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return store.User{}, fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	name := strings.ToLower(strings.TrimSpace(req.Name))
	if CheckUserName(name) != nil {
		name = "" // no user has it
	}

	previous := credentials.Hash(req.PreviousToken)
	known, err := p.store.HadSession(ctx, name, previous)
	if err != nil {
		return store.User{}, err
	}
	lane, key := p.unknown, name
	if known {
		lane, key = p.known, string(previous)
	}
	var user store.User
	err = lane.attempt(ctx, key, func() error {
		user, err = p.check(ctx, name, req.Password)
		return err
	})
	return user, err
}

// Change replaces the password of a logged-in user and ends all their web sessions.
func (p *Password) Change(ctx context.Context, name, current, next string) error {
	return p.known.attempt(ctx, "change:"+name, func() error {
		if _, err := p.check(ctx, name, current); err != nil {
			return err
		}
		hash, err := HashPassword(next)
		if err != nil {
			return err
		}
		return p.store.SetPassword(ctx, name, hash)
	})
}

func (p *Password) check(ctx context.Context, name, password string) (store.User, error) {
	user, err := p.store.User(ctx, name)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return store.User{}, err
	}
	hash := p.dummyHash
	if user.PasswordHash != nil {
		hash = *user.PasswordHash
	}
	match, err := argon2id.ComparePasswordAndHash(password, hash)
	if err != nil {
		return store.User{}, err
	}
	if !match || user.PasswordHash == nil || user.Disabled {
		return store.User{}, ErrRefused
	}
	return user, nil
}
