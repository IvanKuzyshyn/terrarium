// Package config parses process configuration from the environment.
package config

import (
	"fmt"
	"math"
	"strconv"

	"github.com/caarlos0/env/v11"

	"terrarium/internal/run"
)

type Server struct {
	DatabaseURL string `env:"DATABASE_URL,required"`
	Addr        string `env:"TERRARIUM_ADDR" envDefault:":8080"`
	Files
	// Host names login is served on, against DNS rebinding (comma-separated; "localhost" includes the
	// loopback addresses).
	LoginAllowedHosts []string `env:"TERRARIUM_LOGIN_ALLOWED_HOSTS" envDefault:"localhost" envSeparator:","`
	// Requests from the sandbox network are refused, in case the server is ever attached to it.
	SandboxSubnet string `env:"TERRARIUM_SANDBOX_SUBNET" envDefault:"172.31.250.0/24"`
	// GitHub repositories runs may use, as comma-separated owner/name. Empty: none.
	GitHubRepos run.Repos `env:"TERRARIUM_GITHUB_REPOS"`
	// host:port of the Temporal frontend.
	TemporalAddress string `env:"TERRARIUM_TEMPORAL_ADDRESS" envDefault:"temporal:7233"`
	// The worker's bucket, for downloads. The server only reads from it, so its key should allow no more.
	SnapshotBucket   string `env:"TERRARIUM_SNAPSHOT_BUCKET" envDefault:"terrarium-snapshots"`
	SnapshotRegion   string `env:"TERRARIUM_SNAPSHOT_REGION" envDefault:"us-east-1"`
	SnapshotEndpoint string `env:"TERRARIUM_SNAPSHOT_ENDPOINT"`
	StorageKeyFile   string `env:"TERRARIUM_STORAGE_KEY_FILE" envDefault:"/run/secrets/storage_read_key"`
	// See Worker.
	SnapshotCredentialsFile string `env:"TERRARIUM_SNAPSHOT_CREDENTIALS_FILE"`
	// What each user's runs may cost per day. Must match the worker's.
	UserDailyLimit USD `env:"TERRARIUM_USER_DAILY_LIMIT_USD" envDefault:"10"`
}

type Files struct {
	// Directories with the files for sandboxes, network policies and triggers: the shipped ones, then the operator's.
	ConfigDirs []string `env:"TERRARIUM_CONFIG_DIRS" envDefault:"/etc/terrarium,/etc/terrarium-custom" envSeparator:","`
}

type Gateway struct {
	DatabaseURL string `env:"DATABASE_URL,required"`
	Addr        string `env:"TERRARIUM_GATEWAY_ADDR" envDefault:":8080"`
	ProxyAddr   string `env:"TERRARIUM_GATEWAY_PROXY_ADDR" envDefault:":3128"`
	// Files holding the model API keys. Each is optional: without it, only that provider's harness
	// is refused.
	AnthropicKeyFile string `env:"TERRARIUM_ANTHROPIC_API_KEY_FILE" envDefault:"/run/secrets/anthropic_api_key"`
	OpenAIKeyFile    string `env:"TERRARIUM_OPENAI_API_KEY_FILE" envDefault:"/run/secrets/openai_api_key"`
	// File holding the GitHub token pushes and PRs are made with. Optional: without it public repos
	// still clone, but pushes and PRs are refused.
	GitHubTokenFile string `env:"TERRARIUM_GITHUB_TOKEN_FILE" envDefault:"/run/secrets/github_token"`
	// A GitHub App that is used instead of the token where it is installed, and without which mentions start no runs.
	// Optional: its client ID, and the file with its private key.
	GitHubAppClientID string `env:"TERRARIUM_GITHUB_APP_CLIENT_ID"`
	GitHubAppKeyFile  string `env:"TERRARIUM_GITHUB_APP_PRIVATE_KEY_FILE" envDefault:"/run/secrets/github_app_private_key"`
	// Same list as the server's. Here it also stops runs that were created before it changed.
	GitHubRepos run.Repos `env:"TERRARIUM_GITHUB_REPOS"`
	// List prices for the cost estimate.
	PricingFile string `env:"TERRARIUM_PRICING_FILE" envDefault:"/etc/terrarium/pricing.yaml"`
}

type Worker struct {
	DatabaseURL string `env:"DATABASE_URL,required"`
	// Must be the server's: the config file of a run's repository can choose among them when the run starts.
	Files
	// Same list as the server's, for the runs of triggers.
	GitHubRepos run.Repos `env:"TERRARIUM_GITHUB_REPOS"`
	// Serves /healthz only.
	Addr string `env:"TERRARIUM_WORKER_ADDR" envDefault:":8080"`
	// host:port of the Temporal frontend.
	TemporalAddress string `env:"TERRARIUM_TEMPORAL_ADDRESS" envDefault:"temporal:7233"`
	DockerSocket    string `env:"TERRARIUM_DOCKER_SOCKET" envDefault:"/var/run/docker.sock"`
	// Docker network the sandboxes join. Internal: no route to the internet.
	SandboxNetwork string `env:"TERRARIUM_SANDBOX_NETWORK" envDefault:"terrarium-sandbox"`
	// runsc (gVisor) or unsafe-runc (plain containers). Applies to every run; no request or sandbox file can
	// change it.
	SandboxRuntime string `env:"TERRARIUM_SANDBOX_RUNTIME" envDefault:"runsc"`
	// name:ip entries for the sandboxes' /etc/hosts, because Docker DNS does not work under gVisor.
	// Must match the gateway's pinned address and the host names in the two gateway settings below.
	SandboxHosts []string `env:"TERRARIUM_SANDBOX_HOSTS" envDefault:"gateway:172.31.250.2" envSeparator:","`
	// Scopes cleanup to what this deployment made: a label of its sandboxes, and part of the ids of its schedules.
	Instance string `env:"TERRARIUM_INSTANCE" envDefault:"local"`
	// Base URL of the gateway's inference listener as seen from a sandbox. The worker uses it too, to check
	// pull requests.
	GatewayURL string `env:"TERRARIUM_GATEWAY_URL" envDefault:"http://gateway:8080"`
	// host:port of the gateway's CONNECT proxy as seen from a sandbox.
	GatewayProxy string `env:"TERRARIUM_GATEWAY_PROXY" envDefault:"gateway:3128"`
	// Commit identity for work agents push to GitHub; empty leaves git's default.
	GitUserName  string `env:"TERRARIUM_GIT_USER_NAME"`
	GitUserEmail string `env:"TERRARIUM_GIT_USER_EMAIL"`
	// Key that derives each run's gateway secret and sandboxd token.
	SessionKeyFile string `env:"TERRARIUM_SESSION_KEY_FILE" envDefault:"/run/secrets/session_key"`
	// Bucket for the snapshots of ended runs. Objects under runs/ that belong to no run of this
	// deployment's database are deleted, so deployments must not share one.
	SnapshotBucket string `env:"TERRARIUM_SNAPSHOT_BUCKET" envDefault:"terrarium-snapshots"`
	SnapshotRegion string `env:"TERRARIUM_SNAPSHOT_REGION" envDefault:"us-east-1"`
	// URL of an S3-compatible service. Empty: Amazon S3, with the credentials of the instance's role.
	SnapshotEndpoint string `env:"TERRARIUM_SNAPSHOT_ENDPOINT"`
	// Secret key for that service; not used with Amazon S3.
	StorageKeyFile string `env:"TERRARIUM_STORAGE_KEY_FILE" envDefault:"/run/secrets/storage_key"`
	// Temporary credentials for Amazon S3, which the host renews. For hosts whose containers cannot reach the
	// instance metadata service. Empty: the AWS SDK looks for credentials itself.
	SnapshotCredentialsFile string `env:"TERRARIUM_SNAPSHOT_CREDENTIALS_FILE"`
	// How many runs of all users may be running at once; the others wait in a queue.
	MaxRuns int `env:"TERRARIUM_MAX_RUNS" envDefault:"2"`
	// What each user's runs may cost per day, checked when a run starts.
	UserDailyLimit USD `env:"TERRARIUM_USER_DAILY_LIMIT_USD" envDefault:"10"`
}

type Webhook struct {
	DatabaseURL string `env:"DATABASE_URL,required"`
	Addr        string `env:"TERRARIUM_WEBHOOK_ADDR" envDefault:":8080"`
	Files
	// Same list as the server's.
	GitHubRepos run.Repos `env:"TERRARIUM_GITHUB_REPOS"`
	// host:port of the Temporal frontend.
	TemporalAddress string `env:"TERRARIUM_TEMPORAL_ADDRESS" envDefault:"temporal:7233"`
	// File with a line name=value for each secret that trigger files name.
	TriggerSecretsFile string `env:"TERRARIUM_TRIGGER_SECRETS_FILE" envDefault:"/run/secrets/trigger_secrets"`
}

type Migrate struct {
	DatabaseURL string `env:"DATABASE_URL,required"`
}

// USD is a limit in dollars, more than 0.
type USD float64

// UnmarshalText also refuses "NaN", which would switch the limit off, and "Inf".
func (u *USD) UnmarshalText(text []byte) error {
	v, err := strconv.ParseFloat(string(text), 64)
	if err != nil || !(v > 0) || math.IsInf(v, 1) {
		return fmt.Errorf("%q is not an amount in dollars above 0", text)
	}
	*u = USD(v)
	return nil
}

func Load[T any]() (T, error) {
	return env.ParseAs[T]()
}
