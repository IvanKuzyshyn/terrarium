# Adding a trigger source

A trigger starts a run when something happens outside Terrarium. Its file names a **source**, which is where events come
from, a filter and the run to start ([format](operations.md#triggers)). This guide is for developers who add a source in Go.

The sources are [`webhook`](operations.md#webhooks), [`github`](github-app.md) and [`schedule`](operations.md#schedules), in
`platform/internal/trigger`. The source below is an example that no deployment has.

## What happens to an event

| Step | By | If it fails |
|---|---|---|
| Read the request, at most 1 MiB | `Receiver.Receive` | `ErrTooLarge`, not in the delivery log |
| Check who sent it | `Source.Authenticate` | `ErrUnauthenticated`, not in the delivery log |
| Refuse too many requests for one trigger | `Receiver.Admit`, set by the listener | Not in the delivery log |
| Turn it into an event | `Source.Event` | A `Refusal` is logged as `refused`. After any other error the sender should try again |
| Check the event's id and size (256 KB), the filter, and that the repository is allowed | `Receiver.Deliver` | Logged as `refused` or `filtered` |
| Ask `Event.Check`, if the source has set it | `Receiver.Deliver` | As for `Source.Event` |
| Create the run, unless the event already has one or the daily cap is reached | `Receiver.Deliver` | Logged as `duplicate` or `over_cap` |

All of it is in `platform/internal/trigger`. A source does only the second and third step, and can set a check. It cannot change what the
run is: that is in the trigger file. It can only add a task to the prompt, see [below](#events-with-a-task).

## The code

The example takes JSON objects that are signed with a secret
([`platform/internal/trigger/example`](../platform/internal/trigger/example/example.go)):

```go
// Source takes JSON objects with an "id", signed with the trigger's secret.
type Source struct{}

func (Source) Authenticate(r trigger.Request, secret string) bool {
	signature, err := hex.DecodeString(r.Header.Get("X-Example-Signature"))
	return err == nil && hmac.Equal(signature, sign(r.Body, secret))
}

func (Source) Event(_ context.Context, r trigger.Request) (trigger.Event, error) {
	// From the body, which the signature covers. Whoever captures a request could change an id in a header and
	// start another run.
	var body struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(r.Body, &body); err != nil {
		return trigger.Event{}, trigger.Refusal(`the body is not a JSON object with a text "id"`)
	}
	return trigger.Event{ID: body.ID, Data: r.Body}, nil
}

func sign(body []byte, secret string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return mac.Sum(nil)
}
```

Rules for a source:

- **Authenticate the raw body.** Parsing it first would let strangers reach the parser. `Receive` has already refused triggers
  whose secret is not set or is shorter than 32 characters.
- **The id decides what a repeated event is.** The sender must use the same id when it tries again and never use it for
  another event of that trigger. Take it from what the signature covers, if you can.
- **Everyone who can log in sees ids and refusals**, so they must not contain secrets or text from the request.
- **Pass on what the sender sent.** `Deliver` encodes it again, so the filter and the agent see the same.

## Events with a task

The prompt tells the agent to follow nothing in the event. Where the sender is a person who may give tasks, as in a mention on GitHub, an
event can have two more fields:

- **`Task`** is added to the prompt, so the agent does what it says. Put only that person's own words into it, with a sentence on who
  this is and that the rest of the event is still data. Never use texts of others, such as the title of an issue.
- **`Check`** finds out whether this person may do so, now. It comes last because it is slow. Everything that goes wrong in it must be
  an error, never a yes.

Every other source leaves both out. `ReplyTo` has the gateway post the result on GitHub. How the source `github` asks GitHub without having a
credential for it is in the [gateway's contract](contracts/gateway.md#mentions-no-route).

## Connecting it

1. Add its name to `sources` in `platform/internal/catalog/trigger.go`. Trigger files can name it from then on, and
   `config check` knows whether it needs a secret.
2. If it needs settings of its own, add a field with a struct to `triggerFile` in the same file, and update the
   [schema](development.md#tests).
3. Add it to the `trigger.Receiver` in `platform/cmd/terrarium/webhook.go`. That process receives the requests of all sources at
   `/triggers/<name>`, has their secrets and refuses floods (`platform/internal/trigger/listener`). `mise run up` starts it if a
   trigger file names a secret.

**Sources without senders**, such as a clock, have nothing to authenticate and do not implement `Source`. They call
`Receiver.Deliver` with events they make. The clock is in `platform/internal/trigger/schedule`: the planned time is the id, so an activity
that Temporal repeats starts no second run, and `SkipIfActive` lets one run work at a time.

**Secrets.** A trigger file has only the name of a secret. The listener gets all values in one Compose secret, with a line `name=value` for
each, so a new trigger needs no change of `compose.yaml`. They come from the keychain or the environment locally, and from Parameter Store
on AWS. Report missing ones with `Receiver.Problems` at the start, never for each request: strangers could fill the disk with that.

## Testing it

A trigger for the example:

```yaml
source: example
secret: ci
filter:
  conclusion: failure
  branch.name: [main, release]
  actor: { not_in: [dependabot] }
run:
  sandbox: default
  repo: octocat/Hello-World
  harness: claude-code
  prompt: Find out why the build failed.
```

`example_test.go` next to the source sends it signed, forged, repeated, concurrent and hostile requests. Copy it for your source. It also
checks that this guide shows the code as it is.
