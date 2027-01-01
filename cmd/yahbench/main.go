package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"yah/internal/bench"
	"yah/internal/core"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		printUsage()
		return 0
	}
	ctx := context.Background()
	sub := args[0]
	rest := args[1:]

	var code int
	var err error
	switch sub {
	case "check":
		code, err = cmdCheck(ctx, rest)
	case "report":
		err = cmdReport(ctx, rest)
		if err != nil {
			code = 1
		}
	case "eval":
		err = cmdEval(ctx, rest)
		if err != nil {
			code = 1
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", sub)
		printUsage()
		return 2
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	return code
}

func printUsage() {
	fmt.Print(`yahbench — YAH harness benchmark

Usage:
  yahbench check  [--templates-dir <dir>] [--baseline <path>] [--metrics <path>] [--strict] [--json]
  yahbench report [--metrics <path>] [--since <YYYY-MM-DD>] [--target <branch>] [--version <v1,v2>] [--json]
  yahbench eval   [--runtime codex|claude|opencode] [--model <m>] [--effort <e>] [--baseline-ref <ref>] [--baseline-dir <dir>] [--candidate-dir <dir>] [--tasks T1,T2,T3,T4] [--runs <k>] [--budget-tokens <N>] [--out <dir>] [--json]
`)
}

func parseSubcommandFlags(fs *flag.FlagSet, args []string) (bool, error) {
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(os.Stdout)
			fs.Usage()
			return true, nil
		}
		return false, err
	}
	return false, nil
}

func cmdCheck(ctx context.Context, args []string) (int, error) {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	templatesDir := fs.String("templates-dir", "", "override templates directory")
	baselinePath := fs.String("baseline", "", "override baseline JSON path")
	metricsPath := fs.String("metrics", "", "optional yah-metrics.jsonl path for S8 check")
	strict := fs.Bool("strict", false, "treat warnings as errors")
	asJSON := fs.Bool("json", false, "output JSON")
	if help, err := parseSubcommandFlags(fs, args); err != nil {
		return 2, err
	} else if help {
		return 0, nil
	}

	res, err := bench.Check(ctx, bench.CheckOptions{
		TemplatesDir: *templatesDir,
		BaselinePath: *baselinePath,
		MetricsPath:  *metricsPath,
		Strict:       *strict,
	})
	if err != nil {
		return 1, err
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			return 1, err
		}
	} else {
		fmt.Print(bench.FormatCheckResult(res))
	}
	if !res.Passed {
		return 1, nil
	}
	return 0, nil
}

func cmdReport(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	metricsPath := fs.String("metrics", "", "path to yah-metrics.jsonl")
	since := fs.String("since", "", "filter events since YYYY-MM-DD")
	target := fs.String("target", "", "filter by target_branch")
	versions := fs.String("version", "", "comma-separated yah_version filter")
	asJSON := fs.Bool("json", false, "output JSON")
	if help, err := parseSubcommandFlags(fs, args); err != nil || help {
		return err
	}

	mPath := strings.TrimSpace(*metricsPath)
	if mPath == "" {
		git := core.NewExecGitRunner()
		commonDir, err := core.GitCommonDir(ctx, git, ".")
		if err != nil {
			return errors.New("--metrics is required outside a git repository")
		}
		mPath = filepath.Join(commonDir, "yah-metrics.jsonl")
	}

	var verList []string
	if strings.TrimSpace(*versions) != "" {
		verList = strings.Split(*versions, ",")
	}
	res, err := bench.Report(bench.ReportOptions{
		MetricsPath: mPath,
		Since:       *since,
		Target:      *target,
		Versions:    verList,
	})
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	fmt.Print(bench.FormatReportResult(res))
	return nil
}

func cmdEval(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	runtimeName := fs.String("runtime", "codex", "agent runtime: codex|claude|opencode")
	model := fs.String("model", "", "model override")
	effort := fs.String("effort", "", "reasoning effort override")
	baselineRef := fs.String("baseline-ref", "", "git ref for baseline templates")
	baselineDir := fs.String("baseline-dir", "", "directory for baseline templates")
	candidateDir := fs.String("candidate-dir", "", "directory for candidate templates")
	tasks := fs.String("tasks", "T1,T2,T3,T4", "comma-separated task IDs")
	runs := fs.Int("runs", 3, "number of runs per task (k)")
	budgetTokens := fs.Int64("budget-tokens", 0, "max token budget per run")
	outDir := fs.String("out", "", "directory to write eval-report.json and eval-report.md")
	asJSON := fs.Bool("json", false, "output JSON")
	if help, err := parseSubcommandFlags(fs, args); err != nil || help {
		return err
	}

	var taskList []string
	if strings.TrimSpace(*tasks) != "" {
		taskList = strings.Split(*tasks, ",")
	}
	rep, err := bench.RunEval(ctx, bench.EvalOptions{
		Runtime:      *runtimeName,
		Model:        *model,
		Effort:       *effort,
		BaselineRef:  *baselineRef,
		BaselineDir:  *baselineDir,
		CandidateDir: *candidateDir,
		Tasks:        taskList,
		Runs:         *runs,
		BudgetTokens: *budgetTokens,
		OutDir:       *outDir,
	})
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	fmt.Print(bench.FormatEvalReport(rep))
	return nil
}
