// Command labsaccept runs the labs acceptance matrix. See the repository README.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/ConduitIO/labs-acceptance/internal/labsaccept"
)

var version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var err error
	switch os.Args[1] {
	case "lint":
		err = cmdLint(os.Args[2:])
	case "lint-waivers":
		err = cmdLintWaivers(os.Args[2:])
	case "plan":
		err = cmdPlan(os.Args[2:])
	case "run":
		err = cmdRun(ctx, os.Args[2:])
	case "aggregate":
		err = cmdAggregate(os.Args[2:])
	case "workflows":
		err = cmdWorkflows(os.Args[2:])
	case "sandbox":
		err = cmdSandbox(ctx, os.Args[2:])
	case "validate":
		err = cmdValidate(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "labsaccept:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: labsaccept lint|lint-waivers|plan|run|aggregate|sandbox|workflows|validate [flags]")
	os.Exit(2)
}

func cmdLint(args []string) error {
	fs := flag.NewFlagSet("lint", flag.ExitOnError)
	manifest := fs.String("manifest", "manifest.yaml", "manifest path")
	_ = fs.Parse(args)
	m, err := labsaccept.LoadManifest(*manifest)
	if err != nil {
		return err
	}
	fmt.Printf("manifest ok: %d entries\n", len(m))
	return nil
}

// cmdLintWaivers validates waivers.yaml against the manifest and the 90-day cap.
// The cap needs each entry's commit date, so it needs the full git history.
func cmdLintWaivers(args []string) error {
	fs := flag.NewFlagSet("lint-waivers", flag.ExitOnError)
	manifest := fs.String("manifest", "manifest.yaml", "manifest path")
	waivers := fs.String("waivers", "waivers.yaml", "waivers path")
	_ = fs.Parse(args)
	m, err := labsaccept.LoadManifest(*manifest)
	if err != nil {
		return err
	}
	ws, err := labsaccept.LoadWaivers(*waivers, m, labsaccept.GoModSDKResolver)
	if err != nil {
		return err
	}
	dates, err := labsaccept.WaiverCommitDates(*waivers, ws, time.Now())
	if err != nil {
		return err
	}
	if err := labsaccept.CheckWaiverDates(ws, dates); err != nil {
		return err
	}
	fmt.Printf("waivers ok: %d entries\n", len(ws))
	return nil
}

// loadWaiversFlag loads waivers when a path was given. An unreadable or invalid
// file is an error, never "no waivers".
func loadWaiversFlag(path string, m labsaccept.Manifest) (labsaccept.Waivers, error) {
	if path == "" {
		return nil, nil
	}
	return labsaccept.LoadWaivers(path, m, labsaccept.GoModSDKResolver)
}

// cmdPlan prints the GitHub Actions matrix for entries the runner executes itself.
func cmdPlan(args []string) error {
	fs := flag.NewFlagSet("plan", flag.ExitOnError)
	manifest := fs.String("manifest", "manifest.yaml", "manifest path")
	_ = fs.Parse(args)
	m, err := labsaccept.LoadManifest(*manifest)
	if err != nil {
		return err
	}
	type item struct {
		Name string `json:"name"`
		Repo string `json:"repo"`
	}
	include := []item{}
	for _, e := range m {
		if ok, _, _ := e.Runnable(); ok {
			include = append(include, item{Name: e.Name(), Repo: e.Repo})
		}
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"include": include})
}

func cmdRun(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	manifest := fs.String("manifest", "manifest.yaml", "manifest path")
	repo := fs.String("repo", "", "repository to run, as in the manifest")
	out := fs.String("out", "result.json", "result file to write")
	runURL := fs.String("run-url", "", "CI run URL to record")
	baseURL := fs.String("base-url", "", "clone base URL (tests only)")
	fileProto := fs.Bool("allow-file-protocol", false, "allow local clones (tests only)")
	runs := fs.Int("runs", 2, "consecutive runs that must agree")
	project := fs.String("compose-project", "", "unique compose project name")
	rmi := fs.Bool("rmi", false, "remove compose images afterwards")
	waiversPath := fs.String("waivers", "", "reviewed waivers file (waivers.yaml); empty means none")
	_ = fs.Parse(args)
	m, err := labsaccept.LoadManifest(*manifest)
	if err != nil {
		return err
	}
	ws, err := loadWaiversFlag(*waiversPath, m)
	if err != nil {
		return err
	}
	e, ok := m.Find(*repo)
	if !ok {
		return fmt.Errorf("%q is not in the manifest", *repo)
	}
	res, err := labsaccept.RunEntry(ctx, e, labsaccept.RunOptions{
		BaseURL: *baseURL, AllowFileProtocol: *fileProto, RunURL: *runURL, Runs: *runs, ComposeProject: *project,
		RemoveImages: *rmi, RunnerVersion: version, Waivers: ws,
		Logf: func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) },
	})
	if err != nil {
		// Runner-side failure: record infra-failed rather than leaving no evidence.
		res.Outcome, res.Reason = labsaccept.OutcomeInfraFail, labsaccept.Sanitize(err.Error())
	}
	if res.Repo == "" {
		return fmt.Errorf("no result produced: %w", err)
	}
	if res.RanAt == "" {
		res.RanAt = time.Now().UTC().Format(time.RFC3339)
	}
	b, merr := json.MarshalIndent(res, "", "  ")
	if merr != nil {
		return merr
	}
	if werr := os.WriteFile(*out, append(b, '\n'), 0o644); werr != nil {
		return werr
	}
	fmt.Printf("%s: %s (%s)\n", e.Repo, res.Outcome, res.Reason)
	return nil
}

func cmdAggregate(args []string) error {
	fs := flag.NewFlagSet("aggregate", flag.ExitOnError)
	manifest := fs.String("manifest", "manifest.yaml", "manifest path")
	results := fs.String("results", "results", "directory of <name>/result.json")
	out := fs.String("out", "matrix.json", "aggregate JSON to write")
	summary := fs.String("summary", "", "Markdown summary file to append to (e.g. $GITHUB_STEP_SUMMARY)")
	runURL := fs.String("run-url", "", "CI run URL")
	entry := fs.String("entry", "", "the one manifest repo this run is dedicated to; results for any other connector are refused")
	waiversPath := fs.String("waivers", "", "reviewed waivers file (waivers.yaml); empty means none")
	_ = fs.Parse(args)
	raw, err := os.ReadFile(*manifest)
	if err != nil {
		return err
	}
	m, err := labsaccept.ParseManifest(strings.NewReader(string(raw)))
	if err != nil {
		return err
	}
	ws, err := loadWaiversFlag(*waiversPath, m)
	if err != nil {
		return err
	}
	mx, notes, err := labsaccept.AggregateRunWaivers(m, raw, ws, *results, *runURL, *entry, time.Now())
	if err != nil {
		return err
	}
	for _, n := range notes {
		fmt.Fprintln(os.Stderr, "note:", n)
	}
	// Waivers that did not apply are flagged as annotations, not failures.
	for _, e := range mx.Entries {
		for _, n := range e.WaiverNotes {
			fmt.Printf("::warning title=waiver::%s: %s\n", labsaccept.Sanitize(e.Repo), labsaccept.Sanitize(n))
		}
	}
	b, err := json.MarshalIndent(mx, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, append(b, '\n'), 0o644); err != nil {
		return err
	}
	md := mx.Summary()
	fmt.Print(md)
	if *summary != "" {
		f, err := os.OpenFile(*summary, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err := f.WriteString(md); err != nil {
			return err
		}
	}
	if mx.Counts[labsaccept.OutcomeInfraFail] > 0 {
		return fmt.Errorf("%d entries have no result (infra-failed)", mx.Counts[labsaccept.OutcomeInfraFail])
	}
	return nil
}

func cmdValidate(args []string) error {
	fs := flag.NewFlagSet("validate", flag.ExitOnError)
	ci := fs.Bool("require-ci-url", true, "require run_url to be a run of this repository")
	_ = fs.Parse(args)
	for _, p := range fs.Args() {
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		res, err := labsaccept.DecodeResult(f)
		f.Close()
		if err == nil {
			err = res.Validate(*ci)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		fmt.Printf("%s: valid\n", p)
	}
	return nil
}

// cmdSandbox is the process and container hygiene around the test step:
// `sandbox snapshot` before it, `sandbox sweep` after it and before any step
// that holds a token. Sweep exits non-zero if anything it could not remove
// remains.
func cmdSandbox(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: labsaccept sandbox snapshot|sweep --file <path>")
	}
	fs := flag.NewFlagSet("sandbox", flag.ExitOnError)
	file := fs.String("file", "sandbox-snapshot.json", "snapshot file")
	_ = fs.Parse(args[1:])
	switch args[0] {
	case "snapshot":
		s, err := labsaccept.TakeSnapshot(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("snapshot: %d processes, %d containers\n", len(s.PIDs), len(s.Containers))
		return labsaccept.WriteSnapshot(*file, s)
	case "sweep":
		s, err := labsaccept.ReadSnapshot(*file)
		if err != nil {
			return fmt.Errorf("no snapshot, refusing to continue: %w", err)
		}
		out, err := labsaccept.Sweep(ctx, s, func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) })
		fmt.Printf("sweep: killed %d processes %v, removed %d containers\n", len(out.KilledPIDs), out.KilledPIDs, len(out.RemovedContainers))
		return err
	}
	return fmt.Errorf("unknown sandbox command %q", args[0])
}

// cmdWorkflows regenerates .github/workflows/entry-<name>.yml from the manifest.
func cmdWorkflows(args []string) error {
	fs := flag.NewFlagSet("workflows", flag.ExitOnError)
	manifest := fs.String("manifest", "manifest.yaml", "manifest path")
	dir := fs.String("dir", ".github/workflows", "workflow directory")
	_ = fs.Parse(args)
	m, err := labsaccept.LoadManifest(*manifest)
	if err != nil {
		return err
	}
	return labsaccept.WriteEntryWorkflows(m, *dir)
}
