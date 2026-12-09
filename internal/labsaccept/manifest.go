// Package labsaccept is the acceptance-matrix runner for conduitio-labs
// connectors: manifest, runner, event-stream classifier, result schema and
// aggregation. See README.md for the trust model.
package labsaccept

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Suite levels and entry enums. Anything outside these sets is a lint error.
const (
	SuiteV1 = "v1"
	SuiteV2 = "v2"

	SystemReal = "real"
	SystemFake = "fake"

	ServicesCompose          = "compose"
	ServicesServiceContainer = "service-container"
	ServicesNone             = "none"
	ServicesSecrets          = "secrets"

	// DeliveryAtMostOnce declares that the connector's system is at-most-once by
	// protocol (for example core NATS pub/sub): messages published while the
	// pipeline is stopped, restarting or disconnected are lost. It is the only
	// value besides the empty default. See Classify for what it changes.
	DeliveryAtMostOnce = "at-most-once"

	// SidesSource and SidesDestination declare a one-sided connector: the side
	// it has. The empty default is a connector with both. The SDK skips every
	// test of the missing side; only a declared one-sided connector may have
	// those skips counted as side-absent rather than uncovered (see Classify).
	SidesSource      = "source"
	SidesDestination = "destination"

	// DestinationUnverifiedNone declares that the entry's destination acceptance
	// test cannot observe delivery (for example the driver's ReadFromDestination
	// returns its input), so its pass is not evidence.
	DestinationUnverifiedNone = "none"

	DefaultTimeout = 15 * time.Minute
	MaxTimeout     = 60 * time.Minute
)

var (
	alternativeRe = regexp.MustCompile(`^https://github\.com/(ConduitIO|conduitio-labs)/[A-Za-z0-9._-]{1,100}$`)
	repoRe        = regexp.MustCompile(`^conduitio-labs/conduit-connector-[a-z0-9][a-z0-9-]*$`)
	commitRe      = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// composeServiceRe is a compose service name; it cannot start with "-", so it is never read as a flag.
	composeServiceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

// Entry is one labs repository in the matrix. A repository enters the matrix,
// or changes its commit, only through a PR that edits the manifest; entries are
// never derived from a repository's own CI configuration.
type Entry struct {
	// Repo is "conduitio-labs/conduit-connector-<name>".
	Repo string `yaml:"repo"`
	// Commit is the 40-hex commit the runner checks out. It is never a branch or tag.
	Commit string `yaml:"commit"`
	// Suite is the SDK acceptance suite level: v1 or v2.
	Suite string `yaml:"suite"`
	// System declares whether the acceptance test runs against the real system.
	// "fake" entries are recorded but never pass.
	System string `yaml:"system"`
	// Services says how the system under test is provided: compose, service-container, none or secrets.
	Services string `yaml:"services"`
	// ComposeFile is the compose file in the repository, required when Services is compose.
	ComposeFile string `yaml:"compose_file,omitempty"`
	// ComposeServices limits `docker compose up` to the named services, as the
	// connector's own Makefile does when its compose file holds services that
	// cannot run together (for example two that bind the same host port). Empty
	// means every service. Only valid with services: compose.
	ComposeServices []string `yaml:"compose_services,omitempty"`
	// Apt lists Debian packages the connector's build needs on the runner (cgo
	// headers and libraries). Each name must be in AllowedApt; the generated
	// workflow installs exactly that list before any connector code runs.
	Apt []string `yaml:"apt,omitempty"`
	// Package is the Go package directory holding the acceptance test. Default ".".
	Package string `yaml:"package,omitempty"`
	// Run is a regexp over top-level test names selecting the acceptance tests. Default "^TestAcceptance".
	Run string `yaml:"run,omitempty"`
	// Timeout bounds one run of the test binary (Go duration, at most 60m). Default 15m.
	Timeout string `yaml:"timeout,omitempty"`
	// Delivery is empty (the default: the entry is judged as a plain acceptance
	// run) or "at-most-once". An at-most-once entry whose only non-passes are
	// the skips listed as inherent in denylist.go gets the outcome at-most-once,
	// never pass or pass-waived. It never makes a failure pass.
	Delivery string `yaml:"delivery,omitempty"`
	// DeliveryAlternative is the URL of the connector to use for at-least-once
	// delivery of the same system. Required with delivery: at-most-once, so the
	// category label always says where to go.
	DeliveryAlternative string `yaml:"delivery_alternative,omitempty"`
	// Sides is empty (source and destination), "source" or "destination". See
	// SidesSource. It is the only thing that lets the SDK's skip of an absent
	// side be treated as absent; a connector cannot declare it by skipping.
	Sides string `yaml:"sides,omitempty"`
	// DestinationVerification is empty or "none". With "none" the destination
	// acceptance tests are recorded as unverified: a would-be pass or
	// pass-waived becomes skipped, and an at-most-once result says so.
	DestinationVerification string `yaml:"destination_verification,omitempty"`
	// DestinationVerificationReason says why delivery cannot be observed, with a
	// pointer to the code. Required with destination_verification.
	DestinationVerificationReason string `yaml:"destination_verification_reason,omitempty"`
	// Unlisted, when set, is a decision that the connector is not evaluated and not listed, and why. The entry
	// stays in the manifest so the page shows the reason instead of a build failure; the matrix runs nothing for it.
	Unlisted string `yaml:"unlisted,omitempty"`
	// Env is extra environment for the test binary: the address of the compose
	// service the connector's own CI also hands its test. Values are public by
	// construction (the manifest is a public file) and the matrix holds no secrets,
	// so a value is never a credential for anything but the throwaway container.
	// Keys are restricted by Lint so an entry cannot set the loader, Go or runner variables.
	Env map[string]string `yaml:"env,omitempty"`
}

// Name is the repository name without the owner and the "conduit-connector-" prefix.
func (e Entry) Name() string {
	return strings.TrimPrefix(path.Base(e.Repo), "conduit-connector-")
}

// PackageDir returns the package directory with the default applied.
func (e Entry) PackageDir() string {
	if e.Package == "" {
		return "."
	}
	return e.Package
}

// RunPattern returns the test selection pattern with the default applied.
func (e Entry) RunPattern() string {
	if e.Run == "" {
		return "^TestAcceptance"
	}
	return e.Run
}

// TimeoutDuration returns the per-run timeout with the default applied. It
// returns the default on a malformed value; Lint rejects those before a run.
func (e Entry) TimeoutDuration() time.Duration {
	if e.Timeout == "" {
		return DefaultTimeout
	}
	d, err := time.ParseDuration(e.Timeout)
	if err != nil || d <= 0 {
		return DefaultTimeout
	}
	return d
}

// Runnable reports whether the runner can execute the entry itself, and if not,
// the outcome and reason that is recorded instead. Nothing here is a pass.
func (e Entry) Runnable() (bool, Outcome, string) {
	switch {
	case e.Unlisted != "":
		return false, OutcomeUnlisted, e.Unlisted
	case e.Services == ServicesSecrets:
		return false, OutcomeNeedsSecrets, "needs credentials; the matrix holds none and never will"
	case e.Suite == SuiteV2:
		return false, OutcomePending, "suite v2 report verification is not implemented yet"
	case e.Services == ServicesServiceContainer:
		return false, OutcomePending, "service-container systems are not supported by the runner yet"
	}
	return true, "", ""
}

func safeRelPath(p string) bool {
	if p == "" || path.IsAbs(p) || strings.Contains(p, "\\") {
		return false
	}
	c := path.Clean(p)
	return c != ".." && !strings.HasPrefix(c, "../")
}

// Lint returns every problem with the entry. An empty result means the entry is well formed.
func (e Entry) Lint() []string {
	var p []string
	if !repoRe.MatchString(e.Repo) {
		p = append(p, fmt.Sprintf("repo %q must match conduitio-labs/conduit-connector-<name>", e.Repo))
	}
	if !commitRe.MatchString(e.Commit) {
		p = append(p, fmt.Sprintf("commit %q must be a 40-hex SHA (branches and tags are not pins)", e.Commit))
	}
	if e.Suite != SuiteV1 && e.Suite != SuiteV2 {
		p = append(p, fmt.Sprintf("suite %q must be %s or %s", e.Suite, SuiteV1, SuiteV2))
	}
	if e.System != SystemReal && e.System != SystemFake {
		p = append(p, fmt.Sprintf("system %q must be %s or %s", e.System, SystemReal, SystemFake))
	}
	switch e.Services {
	case ServicesCompose:
		if !safeRelPath(e.ComposeFile) {
			p = append(p, "services: compose needs compose_file, a relative path inside the repository")
		}
	case ServicesServiceContainer, ServicesNone, ServicesSecrets:
		if e.ComposeFile != "" {
			p = append(p, "compose_file is only valid with services: compose")
		}
	default:
		p = append(p, fmt.Sprintf("services %q must be compose, service-container, none or secrets", e.Services))
	}
	for _, a := range e.Apt {
		if !AllowedApt[a] {
			p = append(p, fmt.Sprintf("apt package %q is not in the allowlist (internal/labsaccept/manifest.go AllowedApt)", a))
		}
	}
	if len(e.Apt) > MaxEnvVars {
		p = append(p, fmt.Sprintf("apt has %d names, at most %d", len(e.Apt), MaxEnvVars))
	}
	if len(e.ComposeServices) > 0 && e.Services != ServicesCompose {
		p = append(p, "compose_services is only valid with services: compose")
	}
	if len(e.ComposeServices) > MaxEnvVars {
		p = append(p, fmt.Sprintf("compose_services has %d names, at most %d", len(e.ComposeServices), MaxEnvVars))
	}
	for _, sv := range e.ComposeServices {
		if !composeServiceRe.MatchString(sv) {
			p = append(p, fmt.Sprintf("compose_services name %q must match %s", sv, composeServiceRe))
		}
	}
	if e.Package != "" && !safeRelPath(e.Package) {
		p = append(p, fmt.Sprintf("package %q must be a relative path inside the repository", e.Package))
	}
	if _, err := regexp.Compile(e.RunPattern()); err != nil {
		p = append(p, fmt.Sprintf("run %q is not a valid regexp: %v", e.Run, err))
	}
	if e.Timeout != "" {
		d, err := time.ParseDuration(e.Timeout)
		if err != nil || d <= 0 || d > MaxTimeout {
			p = append(p, fmt.Sprintf("timeout %q must be a Go duration in (0, %s]", e.Timeout, MaxTimeout))
		}
	}
	if e.Unlisted != "" && (len(e.Unlisted) > MaxString || !printableASCII(e.Unlisted)) {
		p = append(p, fmt.Sprintf("unlisted reason must be printable ASCII of at most %d bytes", MaxString))
	}
	p = append(p, lintEnv(e.Env)...)
	switch e.Sides {
	case "", SidesSource, SidesDestination:
	default:
		p = append(p, fmt.Sprintf("sides %q must be empty, %s or %s", e.Sides, SidesSource, SidesDestination))
	}
	switch e.DestinationVerification {
	case "":
		if e.DestinationVerificationReason != "" {
			p = append(p, "destination_verification_reason is only valid with destination_verification: none")
		}
	case DestinationUnverifiedNone:
		if strings.TrimSpace(e.DestinationVerificationReason) == "" || len(e.DestinationVerificationReason) > MaxString {
			p = append(p, fmt.Sprintf("destination_verification: none needs destination_verification_reason, 1 to %d bytes", MaxString))
		}
		if e.Sides == SidesSource {
			p = append(p, "destination_verification is meaningless for a source-only connector")
		}
	default:
		p = append(p, fmt.Sprintf("destination_verification %q must be empty or %s", e.DestinationVerification, DestinationUnverifiedNone))
	}
	switch e.Delivery {
	case "":
		if e.DeliveryAlternative != "" {
			p = append(p, "delivery_alternative is only valid with delivery: at-most-once")
		}
	case DeliveryAtMostOnce:
		if !alternativeRe.MatchString(e.DeliveryAlternative) {
			p = append(p, fmt.Sprintf("delivery: at-most-once needs delivery_alternative, a https://github.com/ConduitIO/<repo> or conduitio-labs URL, got %q", e.DeliveryAlternative))
		}
	default:
		p = append(p, fmt.Sprintf("delivery %q must be empty or %s", e.Delivery, DeliveryAtMostOnce))
	}
	return p
}

var (
	envKeyRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	// envValueRe is printable ASCII without control characters or newlines.
	envValueRe = regexp.MustCompile(`^[\x20-\x7e]{1,256}$`)
	// reservedEnvPrefixes and reservedEnvKeys are variables the runner owns or that
	// change how a process is loaded or how Go builds; an entry may not set them.
	reservedEnvPrefixes = []string{"GO", "LD_", "DYLD_", "GITHUB_", "ACTIONS_", "RUNNER_", "DOCKER_", "CGO_", "GIT_", "SSH_", "NODE_", "BASH_"}
	reservedEnvKeys     = map[string]bool{"PATH": true, "HOME": true, "TMPDIR": true, "LANG": true, "IFS": true, "ENV": true, "SHELL": true, "USER": true, "PWD": true}
)

// AllowedApt is every package a manifest entry may ask the runner to install,
// each a development package of a C library a labs connector links through cgo.
// Adding a name is a reviewed change to this file (CODEOWNERS covers it with the
// runner): a package's install scripts run as root on the runner before the
// connector's code, so the list stays short and names only Ubuntu archive packages.
var AllowedApt = map[string]bool{"libsodium-dev": true, "libzmq3-dev": true, "pkg-config": true}

// MaxEnvVars bounds Entry.Env.
const MaxEnvVars = 8

func lintEnv(env map[string]string) []string {
	var p []string
	if len(env) > MaxEnvVars {
		p = append(p, fmt.Sprintf("env has %d variables, at most %d", len(env), MaxEnvVars))
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch {
		case !envKeyRe.MatchString(k):
			p = append(p, fmt.Sprintf("env key %q must match %s", k, envKeyRe))
		case reservedEnvKeys[k] || hasAnyPrefix(k, reservedEnvPrefixes):
			p = append(p, fmt.Sprintf("env key %q is reserved for the runner", k))
		}
		if !envValueRe.MatchString(env[k]) {
			p = append(p, fmt.Sprintf("env %s value must be 1 to 256 printable ASCII characters", k))
		}
	}
	return p
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, x := range prefixes {
		if strings.HasPrefix(s, x) {
			return true
		}
	}
	return false
}

// EnvList renders the entry's env as sorted KEY=value pairs for a process environment.
func (e Entry) EnvList() []string {
	keys := make([]string, 0, len(e.Env))
	for k := range e.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+e.Env[k])
	}
	return out
}

// Manifest is the ordered list of matrix entries.
type Manifest []Entry

// ParseManifest decodes and lints a manifest. Unknown fields are an error, so a
// typo in a field name cannot silently weaken an entry. It returns all problems
// found, joined, never just the first.
func ParseManifest(r io.Reader) (Manifest, error) {
	data, err := io.ReadAll(io.LimitReader(r, 4<<20))
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var m Manifest
	if err := dec.Decode(&m); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	var probs []string
	seen := map[string]bool{}
	for i, e := range m {
		if seen[e.Repo] {
			probs = append(probs, fmt.Sprintf("entry %d: duplicate repo %s", i, e.Repo))
		}
		seen[e.Repo] = true
		for _, s := range e.Lint() {
			probs = append(probs, fmt.Sprintf("entry %d (%s): %s", i, e.Repo, s))
		}
	}
	if len(probs) > 0 {
		return nil, errors.New("manifest lint failed:\n  " + strings.Join(probs, "\n  "))
	}
	return m, nil
}

// LoadManifest reads and lints the manifest file at path.
func LoadManifest(path string) (Manifest, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseManifest(f)
}

// Find returns the entry for repo.
func (m Manifest) Find(repo string) (Entry, bool) {
	for _, e := range m {
		if e.Repo == repo {
			return e, true
		}
	}
	return Entry{}, false
}

func printableASCII(s string) bool {
	for _, r := range s {
		if r < 0x20 || r > 0x7e {
			return false
		}
	}
	return true
}
