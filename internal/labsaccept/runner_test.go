package labsaccept

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fixtureRepos copies every testdata connector into a local git repository
// laid out as <base>/conduitio-labs/conduit-connector-<name> and returns the
// base directory and each repository's HEAD.
func fixtureRepos(t *testing.T) (string, map[string]string) {
	t.Helper()
	if testing.Short() {
		t.Skip("fixture runs build Go test binaries")
	}
	base := t.TempDir()
	heads := map[string]string{}
	dirs, err := os.ReadDir("testdata/connectors")
	if err != nil {
		t.Fatal(err)
	}
	git := func(dir string, args ...string) string {
		c := exec.Command("git", args...)
		c.Dir = dir
		c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for _, d := range dirs {
		dst := filepath.Join(base, "conduitio-labs", "conduit-connector-"+d.Name())
		if err := os.MkdirAll(dst, 0o755); err != nil {
			t.Fatal(err)
		}
		root := filepath.Join("testdata/connectors", d.Name())
		err := filepath.WalkDir(root, func(p string, de os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			if de.IsDir() {
				return os.MkdirAll(filepath.Join(dst, rel), 0o755)
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
		})
		if err != nil {
			t.Fatal(err)
		}
		git(dst, "init", "-q")
		git(dst, "add", "-A")
		git(dst, "commit", "-q", "-m", "fixture")
		heads[d.Name()] = git(dst, "rev-parse", "HEAD")
	}
	return base, heads
}

func runFixture(t *testing.T, base string, heads map[string]string, name, timeout string) Result {
	t.Helper()
	e := Entry{Repo: "conduitio-labs/conduit-connector-" + name, Commit: heads[name], Suite: SuiteV1, System: SystemReal, Services: ServicesNone, Timeout: timeout}
	res, err := RunEntry(context.Background(), e, RunOptions{BaseURL: base, AllowFileProtocol: true})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := jsonMarshal(res); strings.Contains(string(b), "null") {
		t.Fatalf("%s: result marshals a null where the schema wants an array:\n%s", name, b)
	}
	if res.Outcome != OutcomePass {
		// A non-pass result must still be a valid record.
		if verr := res.Validate(false); verr != nil {
			t.Fatalf("%s: result does not validate: %v", name, verr)
		}
	}
	return res
}

func TestRunFixtures(t *testing.T) {
	base, heads := fixtureRepos(t)
	for _, tc := range []struct {
		name    string
		timeout string
		want    Outcome
	}{
		{"pass", "", OutcomePass},
		{"skip", "", OutcomeSkipped},
		{"fail", "", OutcomeFail},
		{"spoof", "", OutcomeFail}, // prints PASS lines, exits 1
		{"fake", "", OutcomeFake},
		{"notest", "", OutcomeNoTest},
		{"panic", "", OutcomeFail},
		{"slow", "2s", OutcomeTimeout},
		{"flaky", "", OutcomeFlaky},
		{"builderr", "", OutcomeBuildFail},
		{"nocases", "", OutcomeNoTest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res := runFixture(t, base, heads, tc.name, tc.timeout)
			if res.Outcome != tc.want {
				t.Fatalf("outcome %s (%s), want %s", res.Outcome, res.Reason, tc.want)
			}
			if res.Commit != heads[tc.name] {
				t.Fatal("result does not carry the pinned commit")
			}
			if tc.want == OutcomePass {
				if len(res.Runs) != 2 || res.BinarySHA256 == "" || len(res.Tests) != 3 || res.AcceptanceSuite.Revision != "sdk@none" || res.GoToolchain == "" {
					t.Fatalf("incomplete evidence: %+v", res)
				}
				if err := res.Validate(false); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestRunFailsClosedOnUnreachableOrWrongPin(t *testing.T) {
	base, heads := fixtureRepos(t)
	e := Entry{Repo: "conduitio-labs/conduit-connector-pass", Commit: strings.Repeat("0", 40), Suite: SuiteV1, System: SystemReal, Services: ServicesNone}
	res, _ := RunEntry(context.Background(), e, RunOptions{BaseURL: base, AllowFileProtocol: true})
	if res.Outcome != OutcomeBuildFail {
		t.Fatalf("unreachable pin: %s (%s)", res.Outcome, res.Reason)
	}
	e = Entry{Repo: "conduitio-labs/conduit-connector-does-not-exist", Commit: heads["pass"], Suite: SuiteV1, System: SystemReal, Services: ServicesNone}
	res, _ = RunEntry(context.Background(), e, RunOptions{BaseURL: base, AllowFileProtocol: true})
	if res.Outcome != OutcomeBuildFail {
		t.Fatalf("missing repo: %s", res.Outcome)
	}
	// Without AllowFileProtocol a local clone is refused: also fail closed.
	e = Entry{Repo: "conduitio-labs/conduit-connector-pass", Commit: heads["pass"], Suite: SuiteV1, System: SystemReal, Services: ServicesNone}
	res, _ = RunEntry(context.Background(), e, RunOptions{BaseURL: base})
	if res.Outcome == OutcomePass {
		t.Fatal("clone over a disallowed protocol passed")
	}
}

func TestRunNotRunnableEntriesNeverPass(t *testing.T) {
	for _, e := range []Entry{
		{Repo: "conduitio-labs/conduit-connector-x", Commit: strings.Repeat("a", 40), Suite: SuiteV1, System: SystemReal, Services: ServicesSecrets},
		{Repo: "conduitio-labs/conduit-connector-x", Commit: strings.Repeat("a", 40), Suite: SuiteV2, System: SystemReal, Services: ServicesNone},
		{Repo: "conduitio-labs/conduit-connector-x", Commit: strings.Repeat("a", 40), Suite: SuiteV1, System: SystemReal, Services: ServicesServiceContainer},
	} {
		res, err := RunEntry(context.Background(), e, RunOptions{})
		if err != nil || res.Outcome == OutcomePass || res.Outcome == "" {
			t.Fatalf("%+v -> %v %v", e, res.Outcome, err)
		}
	}
}

func TestRunnerEnvironmentHasNoTokens(t *testing.T) {
	t.Setenv("GH_TOKEN", "secret")
	t.Setenv("GITHUB_TOKEN", "secret")
	for _, env := range [][]string{buildEnvironment(), dockerEnvironment()} {
		for _, kv := range env {
			if strings.Contains(kv, "secret") || strings.HasPrefix(kv, "GH_") || strings.HasPrefix(kv, "GITHUB_") {
				t.Fatalf("environment leaks %q", strings.SplitN(kv, "=", 2)[0])
			}
		}
	}
}

func TestAggregate(t *testing.T) {
	dir := t.TempDir()
	write := func(artifact string, r Result) {
		d := filepath.Join(dir, artifact)
		_ = os.MkdirAll(d, 0o755)
		b, _ := jsonMarshal(r)
		_ = os.WriteFile(filepath.Join(d, "result.json"), b, 0o644)
	}
	sha := strings.Repeat("c", 40)
	manifest := `
- {repo: conduitio-labs/conduit-connector-aa, commit: ` + sha + `, suite: v1, system: real, services: none}
- {repo: conduitio-labs/conduit-connector-bb, commit: ` + sha + `, suite: v1, system: real, services: none}
- {repo: conduitio-labs/conduit-connector-cc, commit: ` + sha + `, suite: v1, system: real, services: none}
- {repo: conduitio-labs/conduit-connector-dd, commit: ` + sha + `, suite: v1, system: real, services: secrets}
- {repo: conduitio-labs/conduit-connector-ee, commit: ` + sha + `, suite: v1, system: real, services: none}
- {repo: conduitio-labs/conduit-connector-ff, commit: ` + sha + `, suite: v2, system: real, services: none}
`
	m, err := ParseManifest(strings.NewReader(manifest))
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string) Result {
		r := goodPass()
		r.Repo = "conduitio-labs/conduit-connector-" + name
		r.Commit = sha
		return r
	}
	write("result-aa", mk("aa")) // genuine pass
	liar := mk("bb")             // job bb claims to be cc, and passes
	liar.Repo = "conduitio-labs/conduit-connector-cc"
	write("result-bb", liar)
	// cc: no result at all. ee: result for a different commit.
	wrong := mk("ee")
	wrong.Commit = strings.Repeat("d", 40)
	write("result-ee", wrong)

	mx, _, err := Aggregate(m, []byte(manifest), dir, "https://github.com/ConduitIO/labs-acceptance/actions/runs/9", time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Outcome{}
	for _, e := range mx.Entries {
		got[e.Repo[len("conduitio-labs/conduit-connector-"):]] = e.Outcome
		if e.Listable {
			t.Fatalf("%s is listable without the integrity gate", e.Repo)
		}
	}
	want := map[string]Outcome{"aa": OutcomePass, "bb": OutcomeFail, "cc": OutcomeInfraFail, "dd": OutcomeNeedsSecrets, "ee": OutcomeFail, "ff": OutcomePending}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: got %s want %s", k, got[k], v)
		}
	}
	if !strings.Contains(mx.Summary(), "Nothing here is listable") {
		t.Error("summary does not state the integrity-gate limit")
	}
}

// TestEntryEnvReachesTheTestBinary: a connector that skips without its service
// address is skipped without the entry's env and passes with it, and nothing but
// the entry's env is added.
func TestEntryEnvReachesTheTestBinary(t *testing.T) {
	base, heads := fixtureRepos(t)
	t.Setenv("GITHUB_TOKEN", "secret")
	e := Entry{Repo: "conduitio-labs/conduit-connector-envskip", Commit: heads["envskip"], Suite: SuiteV1, System: SystemReal, Services: ServicesNone}
	res, err := RunEntry(context.Background(), e, RunOptions{BaseURL: base, AllowFileProtocol: true})
	if err != nil || res.Outcome != OutcomeSkipped {
		t.Fatalf("without env: %v %s (%s), want skipped", err, res.Outcome, res.Reason)
	}
	e.Env = map[string]string{"FIXTURE_ADDR": "localhost:1"}
	res, err = RunEntry(context.Background(), e, RunOptions{BaseURL: base, AllowFileProtocol: true})
	if err != nil || res.Outcome != OutcomePass {
		t.Fatalf("with env: %v %s (%s), want pass", err, res.Outcome, res.Reason)
	}
}
