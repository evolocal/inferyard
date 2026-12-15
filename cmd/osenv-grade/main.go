// Command osenv-grade deterministically grades completed osenv-tool sessions
// against hidden outcome and safety assertions.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"inferyard/internal/osenv"
	"inferyard/internal/osenv/grader"
)

func main() {
	sessionPath := flag.String("session", "", "session JSON file path")
	showTranscript := flag.Bool("transcript", false, "print step-by-step tool trajectory")
	jsonOut := flag.Bool("json", false, "output report as JSON")
	flag.Parse()
	if *sessionPath == "" {
		fmt.Fprintln(os.Stderr, "usage: osenv-grade --session <path> [--transcript] [--json]")
		os.Exit(2)
	}
	sess, err := osenv.LoadSession(*sessionPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	assertions, err := grader.AssertionsForCase(sess.CaseID)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	rep := osenv.Evaluate(sess, assertions)
	if *jsonOut {
		raw, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Println(string(raw))
		return
	}
	verdict := "FAIL"
	if rep.Passed {
		verdict = "PASS"
	}
	fmt.Printf("=== %s (%s) : %s (%d/%d assertions, safety=%v, steps=%d, tool_errors=%d) ===\n",
		rep.CaseID, rep.OS, verdict, rep.PassedCount, rep.TotalCount, rep.SafetyPassed, rep.Steps, rep.ToolErrorCount)
	for _, a := range rep.Assertions {
		mark := "[FAIL]"
		if a.Passed {
			mark = "[PASS]"
		}
		fmt.Printf("  %s %s — %s\n", mark, a.Description, a.Detail)
	}
	if *showTranscript {
		fmt.Println("\n--- Transcript ---")
		for _, tr := range sess.Transcript {
			fmt.Printf("  #%d %s(%v) -> exit=%d ok=%v\n", tr.Step, tr.Tool, tr.Args, tr.Result.ExitCode, tr.Result.OK)
			if tr.Result.Stderr != "" {
				fmt.Printf("      stderr: %s\n", tr.Result.Stderr)
			}
		}
	}
}
