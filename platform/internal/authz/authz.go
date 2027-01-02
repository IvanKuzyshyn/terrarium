// Package authz decides what a user may do with a run. Who the user is has been settled before
// (internal/auth).
package authz

import (
	"fmt"

	"terrarium/internal/run"
	"terrarium/internal/store"
)

// An Action is something that not every user may do with every run. Viewing is none: every user may view
// every run.
type Action string

const (
	Cancel           Action = "cancel"
	FollowUp         Action = "follow_up"
	DownloadSnapshot Action = "download_snapshot"
)

// Actions are all of them.
var Actions = []Action{Cancel, FollowUp, DownloadSnapshot}

// A Policy is asked before every action, and for each run that is shown to a user.
type Policy interface {
	// Check returns nil if the user may do it with the run, whatever state the run is in. Otherwise the
	// error tells the user who may.
	Check(user store.User, action Action, r store.Run) error
}

// OwnerOrAdmin lets a run's owner and every admin do everything with it. The owner of a trigger's run is no user.
type OwnerOrAdmin struct{}

var verbs = map[Action]string{Cancel: "cancel it", FollowUp: "follow up on it", DownloadSnapshot: "download its snapshot"}

func (OwnerOrAdmin) Check(user store.User, action Action, r store.Run) error {
	if user.Admin || user.Name == r.Owner {
		return nil
	}
	if run.OwnedByTrigger(r.Owner) {
		return fmt.Errorf("only an admin can %s, because %s started the run", verbs[action], r.Owner)
	}
	return fmt.Errorf("only the run's owner (%s) or an admin can %s", r.Owner, verbs[action])
}
