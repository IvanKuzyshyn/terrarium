// Package auth verifies who a user is. Each way to log in is a Provider; sessions, API tokens and
// what a user may do (internal/authz) are the same for all of them and live elsewhere.
package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"

	"terrarium/internal/store"
)

// A Provider is one way to log in, served at POST /login/<name>.
type Provider interface {
	// Authenticate returns the user that the credentials, the request's JSON body, belong to. It must
	// read the user before it checks the credentials, because the session gets that user's epoch:
	// otherwise a password change in between would not end it.
	//
	// The errors a client may see are ErrRefused, ErrMalformed and *ThrottledError.
	Authenticate(ctx context.Context, credentials json.RawMessage) (store.User, error)
}

var (
	// ErrRefused never says why, or it would tell which users exist.
	ErrRefused   = errors.New("login refused")
	ErrMalformed = errors.New("malformed credentials")
)

// ThrottledError means that nothing was checked and the client has to wait.
type ThrottledError struct{ RetryAfter time.Duration }

func (e *ThrottledError) Error() string {
	return fmt.Sprintf("too many attempts, try again in %d s", e.Seconds())
}

func (e *ThrottledError) Seconds() int { return int(math.Ceil(e.RetryAfter.Seconds())) }

var userName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,38}$`)

// CheckUserName returns an error that says what a user name must look like.
func CheckUserName(name string) error {
	if !userName.MatchString(name) {
		return errors.New("name must be 1-39 characters: a-z, 0-9, '.', '_' or '-', starting with a letter or digit")
	}
	return nil
}
