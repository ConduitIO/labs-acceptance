package labsaccept

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

const testRunURL = "https://github.com/ConduitIO/labs-acceptance/actions/runs/9"

func entryFixture(t *testing.T, dir string, results map[string]Result) (Manifest, []byte) {
	t.Helper()
	sha := strings.Repeat("c", 40)
	manifest := `
- {repo: conduitio-labs/conduit-connector-aa, commit: ` + sha + `, suite: v1, system: real, services: none}
- {repo: conduitio-labs/conduit-connector-bb, commit: ` + sha + `, suite: v1, system: real, services: none}
`
	m, err := ParseManifest(strings.NewReader(manifest))
	if err != nil {
		t.Fatal(err)
	}
	for artifact, r := range results {
		d := filepath.Join(dir, artifact)
		_ = os.MkdirAll(d, 0o755)
		b, _ := jsonMarshal(r)
		if err := os.WriteFile(filepath.Join(d, "result.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return m, []byte(manifest)
}

func passFor(name, runURL string) Result {
	r := goodPass()
	r.Repo = "conduitio-labs/conduit-connector-" + name
	r.Commit = strings.Repeat("c", 40)
	r.RunURL = runURL
	return r
}

// A run is dedicated to one entry. A result for another connector is refused
// even when it sits in this entry's own artifact directory and everything else
// about it is valid.
func TestAggregateRunRefusesAResultForAnotherConnector(t *testing.T) {
	dir := t.TempDir()
	// Connector aa's run found a result claiming to be bb, in aa's own artifact.
	m, raw := entryFixture(t, dir, map[string]Result{"result-aa": passFor("bb", testRunURL)})
	mx, notes, err := AggregateRun(m, raw, dir, testRunURL, "conduitio-labs/conduit-connector-aa", time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(mx.Entries) != 1 || mx.Entries[0].Repo != "conduitio-labs/conduit-connector-aa" {
		t.Fatalf("a dedicated run must report only its own entry: %+v", mx.Entries)
	}
	if o := mx.Entries[0].Outcome; o == OutcomePass || mx.Entries[0].Result != nil {
		t.Fatalf("forged result accepted: outcome %s", o)
	}
	if !strings.Contains(strings.Join(notes, "\n"), "rejected") {
		t.Fatalf("rejection not reported: %v", notes)
	}

	// A well-formed result for the neighbour in the neighbour's own artifact
	// directory: valid on its face, but not this run's entry, so it must not
	// satisfy aa and must be reported.
	dir2 := t.TempDir()
	m, raw = entryFixture(t, dir2, map[string]Result{"result-bb": passFor("bb", testRunURL)})
	mx, notes, err = AggregateRun(m, raw, dir2, testRunURL, "conduitio-labs/conduit-connector-aa", time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if mx.Entries[0].Outcome != OutcomeInfraFail || mx.Entries[0].Result != nil {
		t.Fatalf("aa must have no result: %+v", mx.Entries[0])
	}
	if !strings.Contains(strings.Join(notes, "\n"), "other than this run's entry") {
		t.Fatalf("rejection not reported: %v", notes)
	}
}

func TestAggregateRunRefusesAResultFromAnotherRun(t *testing.T) {
	dir := t.TempDir()
	other := "https://github.com/ConduitIO/labs-acceptance/actions/runs/8"
	m, raw := entryFixture(t, dir, map[string]Result{"result-aa": passFor("aa", other)})
	mx, _, err := AggregateRun(m, raw, dir, testRunURL, "conduitio-labs/conduit-connector-aa", time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if mx.Entries[0].Outcome == OutcomePass {
		t.Fatal("a result carrying another run's URL was accepted")
	}
}

func TestAggregateRunAcceptsItsOwnEntry(t *testing.T) {
	dir := t.TempDir()
	m, raw := entryFixture(t, dir, map[string]Result{"result-aa": passFor("aa", testRunURL)})
	mx, _, err := AggregateRun(m, raw, dir, testRunURL, "conduitio-labs/conduit-connector-aa", time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if mx.Entries[0].Outcome != OutcomePass {
		t.Fatalf("own result refused: %+v", mx.Entries[0])
	}
	if _, _, err := AggregateRun(m, raw, dir, testRunURL, "conduitio-labs/conduit-connector-zz", time.Unix(0, 0)); err == nil {
		t.Fatal("an entry not in the manifest must be an error")
	}
}

// Nothing in this workflow's output is listable until a consumer verifies the
// run-to-entry binding and the integrity gate exists. This holds for every
// outcome, including a clean pass, and for the matrix as a whole.
func TestNothingIsListable(t *testing.T) {
	dir := t.TempDir()
	m, raw := entryFixture(t, dir, map[string]Result{"result-aa": passFor("aa", testRunURL), "result-bb": passFor("bb", testRunURL)})
	for _, entry := range []string{"", "conduitio-labs/conduit-connector-aa"} {
		mx, _, err := AggregateRun(m, raw, dir, testRunURL, entry, time.Unix(0, 0))
		if err != nil {
			t.Fatal(err)
		}
		if mx.Publishable {
			t.Fatal("matrix is publishable")
		}
		for _, want := range []string{IntegrityGateBlocker, CrossEntryForgeryBlocker} {
			if !contains(mx.PublishBlockers, want) {
				t.Errorf("matrix lacks blocker %q", want)
			}
		}
		for _, e := range mx.Entries {
			if e.Listable || !contains(e.Blockers, CrossEntryForgeryBlocker) || !contains(e.Blockers, IntegrityGateBlocker) {
				t.Errorf("%s (%s): listable=%v blockers=%v", e.Repo, e.Outcome, e.Listable, e.Blockers)
			}
		}
		if !strings.Contains(mx.Summary(), CrossEntryForgeryBlocker) {
			t.Error("summary does not state the forgery blocker")
		}
	}
}

// Nothing may turn listability on by accident: no non-test source assigns
// Listable or Publishable true. Removing a blocker must be a visible edit to
// this test as well as to the code.
func TestNoCodePathMakesRowsListable(t *testing.T) {
	re := regexp.MustCompile(`(Listable|Publishable)\s*(:|=)\s*true`)
	roots := []string{".", "../../cmd/labsaccept"}
	for _, root := range roots {
		files, _ := filepath.Glob(filepath.Join(root, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			b, _ := os.ReadFile(f)
			if re.Match(b) {
				t.Errorf("%s makes rows listable; the blockers in aggregate.go must be lifted deliberately, with this test", f)
			}
		}
	}
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func TestSelectVictims(t *testing.T) {
	procs := []procInfo{
		{1, 0, "Ss", "init"},
		{100, 1, "Ssl", "Runner.Listener"},     // existed before: kept
		{200, 100, "S", "bash"},                // step shell: ancestor of self
		{300, 200, "Sl", "labsaccept"},         // self
		{400, 1, "S", "sleep"},                 // setsid child of the test: killed
		{401, 400, "S", "sleep"},               // its child: killed
		{500, 1, "Sl", "containerd-shim-runc"}, // container runtime: left to container removal
		{501, 500, "Ss", "redis-server"},       // inside a container
		{600, 1, "Z", "defunct"},               // zombie: cannot be killed
		{700, 300, "R", "ps"},                  // sweep's own child
	}
	had := map[int]bool{1: true, 100: true}
	got := selectVictims(procs, had, 300, nil)
	if want := []int{400, 401}; !reflect.DeepEqual(got, want) {
		t.Fatalf("victims %v, want %v", got, want)
	}
}

func TestParsePS(t *testing.T) {
	got := parsePS([]byte("  1     0 Ss   systemd\n 22     1 S+   sleep\nbad line\n"))
	if len(got) != 2 || got[1].pid != 22 || got[1].ppid != 1 || got[1].comm != "sleep" {
		t.Fatalf("parsePS: %+v", got)
	}
}

// Kernel threads ignore SIGKILL: the same three pids came back as victims in all
// six rounds of run 47459965390 and the sweep never converged. They are children
// of kthreadd (pid 2); none is a victim.
func TestSelectVictimsSkipsKernelThreads(t *testing.T) {
	procs := []procInfo{
		{1, 0, "Ss", "init"},
		{2, 0, "S", "kthreadd"},
		{200, 1, "S", "bash"},
		{300, 200, "Sl", "labsaccept"}, // self
		{6414, 2, "I", "kworker/1:2"},  // child of kthreadd
		{6415, 6414, "I", "kworker-child"},
		{400, 1, "S", "sleep"}, // a real stranger
	}
	got := selectVictims(procs, map[int]bool{1: true}, 300, nil)
	if want := []int{400}; !reflect.DeepEqual(got, want) {
		t.Fatalf("victims %v, want %v", got, want)
	}
}

// A process whose main thread exited while other threads run shows as "Zl" but is
// alive; it is a victim. A plain zombie is not.
func TestSelectVictimsZlWithLiveThreads(t *testing.T) {
	procs := []procInfo{
		{1, 0, "Ss", "init"},
		{300, 1, "Sl", "labsaccept"}, // self
		{500, 1, "Zl", "leaderless"}, // threads still running
		{600, 1, "Z", "defunct"},     // zombie, nothing left
	}
	live := func(pid int) bool { return pid == 500 }
	got := selectVictims(procs, map[int]bool{1: true}, 300, live)
	if want := []int{500}; !reflect.DeepEqual(got, want) {
		t.Fatalf("victims %v, want %v", got, want)
	}
	if got := selectVictims(procs, map[int]bool{1: true}, 300, nil); len(got) != 0 {
		t.Fatalf("without a live-thread check zombies must be skipped, got %v", got)
	}
}
