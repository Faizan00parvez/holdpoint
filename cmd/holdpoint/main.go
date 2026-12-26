package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Faizan00parvez/holdpoint/internal/engine"
)

const holdpointVersion = "v0.1.0"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}

	switch args[0] {
	case "version":
		if len(args) != 1 {
			fmt.Fprintln(stderr, "usage: holdpoint version")
			return 2
		}
		fmt.Fprintf(stdout, "holdpoint %s (argo-rollouts %s)\n", holdpointVersion, engine.ArgoRolloutsVersion)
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
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(stderr)
	format := fs.String("format", "text", "output format: text or json")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *format != "text" && *format != "json" {
		fmt.Fprintf(stderr, "invalid --format %q (expected text or json)\n", *format)
		return 2
	}
	specPaths := fs.Args()
	if len(specPaths) == 0 {
		fmt.Fprintln(stderr, "usage: holdpoint test [--format text|json] <spec.yaml> [spec2.yaml...]")
		return 2
	}

	suites := make([]*engine.SuiteResult, 0, len(specPaths))
	allPassed := true
	for _, specPath := range specPaths {
		suite, err := engine.RunSpecFile(specPath)
		if err != nil {
			var cfgErr *engine.ConfigError
			if errors.As(err, &cfgErr) {
				fmt.Fprintf(stderr, "error: %v\n", err)
				return 2
			}
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		if !suite.Passed {
			allPassed = false
		}
		suites = append(suites, suite)
	}

	switch *format {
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

	if allPassed {
		return 0
	}
	return 1
}

func writeTextReport(w io.Writer, suites []*engine.SuiteResult) {
	total := 0
	passed := 0
	for _, suite := range suites {
		fmt.Fprintf(w, "SPEC %s (template: %s)\n", suite.SpecPath, suite.TemplateName)
		for _, tc := range suite.Tests {
			total++
			status := "FAIL"
			if tc.Passed {
				status = "PASS"
				passed++
			}
			if tc.Phase != "" {
				fmt.Fprintf(w, "  %s %s (phase=%s)\n", status, tc.Name, tc.Phase)
			} else {
				fmt.Fprintf(w, "  %s %s\n", status, tc.Name)
			}
			if tc.Error != "" {
				fmt.Fprintf(w, "    error: %s\n", tc.Error)
			}
			for _, m := range tc.Metrics {
				fmt.Fprintf(w, "    metric %s: phase=%s count=%d ok=%d fail=%d inc=%d err=%d cerr=%d steps=[%s]\n",
					m.Name, m.Phase, m.Count, m.Successful, m.Failed, m.Inconclusive, m.Error, m.ConsecutiveError,
					strings.Join(m.Measurements, ","))
			}
			for _, f := range tc.Failures {
				fmt.Fprintf(w, "    assert: %s\n", f)
			}
		}
	}
	fmt.Fprintf(w, "SUMMARY %d/%d passed\n", passed, total)
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintln(w, "  holdpoint test [--format text|json] <spec.yaml> [spec2.yaml...]")
	fmt.Fprintln(w, "  holdpoint version")
}
