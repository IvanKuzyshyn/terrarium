package run

import (
	"regexp"

	"github.com/google/uuid"
)

// What a follow-up starts with. Each value includes the ones below it.
const (
	InheritedConversation = "conversation" // the agent goes on where the earlier run stopped
	InheritedWorkspace    = "workspace"    // its files, but not its conversation
	InheritedResult       = "result"       // its outcome and branch, in a clean workspace
)

// FollowUp is the part of a run that continues an earlier one.
type FollowUp struct {
	Of         uuid.UUID
	StartClean bool
	// Branch is where the earlier run published its work, if it did. It was pushed through the gateway, so it
	// has the prefix of that run or of one before it. This run may push to it too.
	Branch string
	// Inherited is empty until the worker has prepared the sandbox.
	Inherited string
	// Reason is why Inherited is less than InheritedConversation although the user did not ask for it.
	Reason string
}

// Agents choose the end of the name, and it goes into the instructions of the next one.
var inheritablePattern = regexp.MustCompile(`^terrarium/[0-9a-f-]{36}/[A-Za-z0-9._/+#@=-]{1,200}$`)

// Inheritable reports whether a follow-up may continue on a branch.
func Inheritable(branch string) bool { return inheritablePattern.MatchString(branch) }
