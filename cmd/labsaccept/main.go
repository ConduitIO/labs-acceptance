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
	case "plan":
		err = cmdPlan(os.Args[2:])
	case "run":
		err = cmdRun(ctx, os.Args[2:])
	case "aggregate":
		err = cmdAggregate(os.Args[2:])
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
	fmt.Fprintln(os.Stderr, "usage: labsaccept lint|plan|run|aggregate|validate [flags]")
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
	_ = fs.Parse(args)
	m, err := labsaccept.LoadManifest(*manifest)
	if err != nil {
		return err
	}
	e, ok := m.Find(*repo)
	if !ok {
		return fmt.Errorf("%q is not in the manifest", *repo)
	}
	res, err := labsaccept.RunEntry(ctx, e, labsaccept.RunOptions{
		BaseURL: *baseURL, AllowFileProtocol: *fileProto, RunURL: *runURL, Runs: *runs, ComposeProject: *project,
		RemoveImages: *rmi, RunnerVersion: version,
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
	_ = fs.Parse(args)
	raw, err := os.ReadFile(*manifest)
	if err != nil {
		return err
	}
	m, err := labsaccept.ParseManifest(strings.NewReader(string(raw)))
	if err != nil {
		return err
	}
	mx, notes, err := labsaccept.Aggregate(m, raw, *results, *runURL, time.Now())
	if err != nil {
		return err
	}
	for _, n := range notes {
		fmt.Fprintln(os.Stderr, "note:", n)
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
