package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"

	"github.com/Faizan00parvez/holdpoint/internal/engine"
)

// version is overridden at build time with -ldflags "-X main.version=v0.1.0".
// When installed via `go install ...@v0.1.0`, resolvedVersion falls back to build info.
var version = "dev"

func resolvedVersion() string {
	if version != "" && version != "dev" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		if v := info.Main.Version; v != "" && v != "(devel)" {
			return v
		}
	}
	return version
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}

	switch args[0] {
	case "version", "--version", "-version":
		if len(args) != 1 {
			fmt.Fprintln(stderr, "usage: holdpoint version")
			return 2
		}
		fmt.Fprintf(stdout, "holdpoint %s (argo-rollouts %s)\n", resolvedVersion(), engine.ArgoRolloutsVersion)
		return 0
	case "test":
		return runTestCommand(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		printUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n", args[0])
		printUsage(stderr)
		return 2
	}
}

func runTestCommand(args []string, stdout, stderr io.Writer) int {
	format, patterns, err := parseTestArgs(args)
	if errors.Is(err, flag.ErrHelp) {
		printTestUsage(stdout)
		return 0
	}
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		printTestUsage(stderr)
		return 2
	}
	if format != "text" && format != "json" {
		fmt.Fprintf(stderr, "invalid --format %q (expected text or json)\n", format)
		return 2
	}
	if len(patterns) == 0 {
		printTestUsage(stderr)
		return 2
	}

	suites := make([]*engine.SuiteResult, 0, len(patterns))
	hasConfigErr := false
	hasTestFailure := false

	specPaths, expandErrs := expandSpecPatterns(patterns)
	for _, e := range expandErrs {
		hasConfigErr = true
		suites = append(suites, e)
	}

	for _, specPath := range specPaths {
		suite, err := engine.RunSpecFile(specPath)
		if err != nil {
			var cfgErr *engine.ConfigError
			if errors.As(err, &cfgErr) {
				hasConfigErr = true
			} else {
				hasTestFailure = true
			}
			suites = append(suites, &engine.SuiteResult{
				SpecPath: displayPath(specPath),
				Passed:   false,
				Error:    err.Error(),
			})
			continue
		}
		suite.SpecPath = displayPath(suite.SpecPath)
		suite.TemplatePath = displayPath(suite.TemplatePath)
		if !suite.Passed {
			hasTestFailure = true
		}
		suites = append(suites, suite)
	}

	allPassed := !hasConfigErr && !hasTestFailure

	switch format {
	case "json":
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		payload := struct {
			Passed bool                  `json:"passed"`
			Suites []*engine.SuiteResult `json:"suites"`
		}{
			Passed: allPassed,
			Suites: suites,
		}
		if err := enc.Encode(payload); err != nil {
			fmt.Fprintf(stderr, "error encoding json output: %v\n", err)
			return 2
		}
	default:
		writeTextReport(stdout, suites)
	}

	if hasConfigErr {
		return 2
	}
	if hasTestFailure {
		return 1
	}
	return 0
}

// parseTestArgs accepts --format/-format and --help/-h in any position around spec paths.
func parseTestArgs(args []string) (format string, specPatterns []string, err error) {
	format = "text"
	endOfFlags := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if endOfFlags {
			specPatterns = append(specPatterns, arg)
			continue
		}
		switch {
		case arg == "--":
			endOfFlags = true
		case arg == "-h" || arg == "--help" || arg == "-help":
			return "", nil, flag.ErrHelp
		case arg == "--format" || arg == "-format":
			if i+1 >= len(args) {
				return "", nil, fmt.Errorf("flag %s needs an argument", arg)
			}
			i++
			format = args[i]
		case strings.HasPrefix(arg, "--format="):
			format = strings.TrimPrefix(arg, "--format=")
		case strings.HasPrefix(arg, "-format="):
			format = strings.TrimPrefix(arg, "-format=")
		case strings.HasPrefix(arg, "-") && arg != "-":
			return "", nil, fmt.Errorf("unknown flag %s", arg)
		default:
			specPatterns = append(specPatterns, arg)
		}
	}
	return format, specPatterns, nil
}

func expandSpecPatterns(patterns []string) ([]string, []*engine.SuiteResult) {
	var paths []string
	var errSuites []*engine.SuiteResult
	for _, pat := range patterns {
		if !strings.ContainsAny(pat, "*?[") {
			paths = append(paths, pat)
			continue
		}
		matches, err := filepath.Glob(pat)
		if err != nil {
			errSuites = append(errSuites, &engine.SuiteResult{
				SpecPath: displayPath(pat),
				Passed:   false,
				Error:    fmt.Sprintf("invalid glob pattern %q: %v", pat, err),
			})
			continue
		}
		if len(matches) == 0 {
			errSuites = append(errSuites, &engine.SuiteResult{
				SpecPath: displayPath(pat),
				Passed:   false,
				Error:    fmt.Sprintf("no spec files matched %q", pat),
			})
			continue
		}
		paths = append(paths, matches...)
	}
	return paths, errSuites
}

func displayPath(p string) string {
	if p == "" {
		return ""
	}
	cwd, err := os.Getwd()
	if err != nil {
		return filepath.ToSlash(p)
	}
	abs := p
	if !filepath.IsAbs(abs) {
		resolved, err := filepath.Abs(abs)
		if err != nil {
			return filepath.ToSlash(p)
		}
		abs = resolved
	}
	rel, err := filepath.Rel(cwd, abs)
	if err != nil {
		return filepath.ToSlash(p)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(p)
	}
	return filepath.ToSlash(rel)
}

func writeTextReport(w io.Writer, suites []*engine.SuiteResult) {
	total := 0
	passed := 0
	specErrors := 0
	for _, suite := range suites {
		if suite.Error != "" {
			specErrors++
			fmt.Fprintf(w, "SPEC %s\n", suite.SpecPath)
			fmt.Fprintf(w, "  ERROR %s\n", suite.Error)
			continue
		}
		fmt.Fprintf(w, "SPEC %s (template: %s)\n", suite.SpecPath, suite.TemplateName)
		for _, tc := range suite.Tests {
			total++
			if tc.Passed {
				passed++
				if tc.Phase != "" {
					fmt.Fprintf(w, "  PASS %s (got %s, as expected)\n", tc.Name, tc.Phase)
				} else {
					fmt.Fprintf(w, "  PASS %s\n", tc.Name)
				}
			} else {
				if tc.Phase != "" {
					fmt.Fprintf(w, "  FAIL %s (got %s)\n", tc.Name, tc.Phase)
				} else {
					fmt.Fprintf(w, "  FAIL %s\n", tc.Name)
				}
			}
			if !tc.Passed && tc.Message != "" {
				fmt.Fprintf(w, "    reason: %s\n", tc.Message)
			}
			if tc.Error != "" {
				fmt.Fprintf(w, "    error: %s\n", tc.Error)
			}
			for _, m := range tc.Metrics {
				fmt.Fprintf(w, "    metric %s: phase=%s count=%d ok=%d fail=%d inconclusive=%d error=%d consec-err=%d steps=[%s]\n",
					m.Name, m.Phase, m.Count, m.Successful, m.Failed, m.Inconclusive, m.Error, m.ConsecutiveError,
					strings.Join(m.Measurements, ","))
				showDetails := !tc.Passed || m.Phase == "Failed" || m.Phase == "Error" || m.Phase == "Inconclusive"
				if showDetails {
					if m.Message != "" {
						fmt.Fprintf(w, "      reason: %s\n", m.Message)
					}
					if len(m.Values) > 0 {
						fmt.Fprintf(w, "      values: [%s]\n", strings.Join(m.Values, ", "))
					}
				}
			}
			for _, f := range tc.Failures {
				fmt.Fprintf(w, "    assert: %s\n", f)
			}
			for _, warn := range tc.Warnings {
				fmt.Fprintf(w, "    warning: %s\n", warn)
			}
		}
	}
	if specErrors > 0 {
		fmt.Fprintf(w, "SUMMARY %d/%d passed (%d spec error(s))\n", passed, total, specErrors)
		return
	}
	fmt.Fprintf(w, "SUMMARY %d/%d passed\n", passed, total)
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintln(w, "  holdpoint test [--format text|json] <spec.yaml> [spec2.yaml...]")
	fmt.Fprintln(w, "  holdpoint version | --version")
}

func printTestUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintln(w, "  holdpoint test [--format text|json] <spec.yaml> [spec2.yaml...]")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Flags:")
	fmt.Fprintln(w, "  --format text|json  output format (default: text)")
	fmt.Fprintln(w, "  -h, --help          show help for holdpoint test")
}
