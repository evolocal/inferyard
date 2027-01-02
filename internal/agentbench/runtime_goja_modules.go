package agentbench

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/dop251/goja"
)

var workspacePublicTestSuites = []string{
	"tests/regression.test.js",
	"tests/public.test.js",
}

func (sb *GojaSandbox) buildPathModule() goja.Value {
	obj := sb.vm.NewObject()
	_ = obj.Set("sep", string(filepath.Separator))
	_ = obj.Set("join", func(call goja.FunctionCall) goja.Value {
		parts := make([]string, 0, len(call.Arguments))
		for _, a := range call.Arguments {
			parts = append(parts, a.String())
		}
		return sb.vm.ToValue(filepath.Join(parts...))
	})
	_ = obj.Set("resolve", func(call goja.FunctionCall) goja.Value {
		cur := sb.wsRoot
		for _, a := range call.Arguments {
			p := a.String()
			if filepath.IsAbs(p) {
				cur = filepath.Clean(p)
			} else {
				cur = filepath.Clean(filepath.Join(cur, p))
			}
		}
		return sb.vm.ToValue(cur)
	})
	_ = obj.Set("normalize", func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 {
			return sb.vm.ToValue(".")
		}
		return sb.vm.ToValue(filepath.Clean(call.Arguments[0].String()))
	})
	_ = obj.Set("basename", func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 {
			return sb.vm.ToValue("")
		}
		base := filepath.Base(call.Arguments[0].String())
		if len(call.Arguments) > 1 {
			ext := call.Arguments[1].String()
			base = strings.TrimSuffix(base, ext)
		}
		return sb.vm.ToValue(base)
	})
	_ = obj.Set("dirname", func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 {
			return sb.vm.ToValue(".")
		}
		return sb.vm.ToValue(filepath.Dir(call.Arguments[0].String()))
	})
	_ = obj.Set("extname", func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 {
			return sb.vm.ToValue("")
		}
		return sb.vm.ToValue(filepath.Ext(call.Arguments[0].String()))
	})
	_ = obj.Set("isAbsolute", func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 {
			return sb.vm.ToValue(false)
		}
		return sb.vm.ToValue(filepath.IsAbs(call.Arguments[0].String()))
	})
	return obj
}

func (sb *GojaSandbox) buildFSModule() goja.Value {
	obj := sb.vm.NewObject()
	_ = obj.Set("readFileSync", func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 {
			panic(sb.vm.NewTypeError("fs.readFileSync requires a path"))
		}
		reqPath := call.Arguments[0].String()
		safePath, err := sb.resolveWithinWorkspace(reqPath)
		if err != nil {
			panic(sb.vm.NewGoError(err))
		}
		data, err := os.ReadFile(safePath)
		if err != nil {
			panic(sb.vm.NewGoError(err))
		}
		if len(call.Arguments) > 1 && !goja.IsUndefined(call.Arguments[1]) && !goja.IsNull(call.Arguments[1]) {
			return sb.vm.ToValue(string(data))
		}
		bufObj := sb.vm.NewObject()
		text := string(data)
		_ = bufObj.Set("length", len(data))
		_ = bufObj.Set("toString", func(goja.FunctionCall) goja.Value {
			return sb.vm.ToValue(text)
		})
		return bufObj
	})
	_ = obj.Set("existsSync", func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 {
			return sb.vm.ToValue(false)
		}
		reqPath := call.Arguments[0].String()
		safePath, err := sb.resolveWithinWorkspace(reqPath)
		if err != nil {
			panic(sb.vm.NewGoError(err))
		}
		_, statErr := os.Stat(safePath)
		return sb.vm.ToValue(statErr == nil)
	})
	return obj
}

func (sb *GojaSandbox) buildCryptoModule() goja.Value {
	obj := sb.vm.NewObject()
	_ = obj.Set("createHash", func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 {
			panic(sb.vm.NewTypeError("crypto.createHash requires an algorithm"))
		}
		alg := strings.ToLower(strings.TrimSpace(call.Arguments[0].String()))
		if alg != "sha256" && alg != "sha-256" {
			panic(sb.vm.NewGoError(fmt.Errorf("unsupported hash algorithm %q (only sha256 is supported)", alg)))
		}
		h := sha256.New()
		digested := false

		hashObj := sb.vm.NewObject()
		_ = hashObj.Set("update", func(c goja.FunctionCall) goja.Value {
			if digested {
				panic(sb.vm.NewGoError(errors.New("Digest already called")))
			}
			if len(c.Arguments) > 0 && !goja.IsUndefined(c.Arguments[0]) {
				_, _ = h.Write([]byte(c.Arguments[0].String()))
			}
			return hashObj
		})
		_ = hashObj.Set("digest", func(c goja.FunctionCall) goja.Value {
			if digested {
				panic(sb.vm.NewGoError(errors.New("Digest already called")))
			}
			digested = true
			sum := h.Sum(nil)
			enc := "hex"
			if len(c.Arguments) > 0 && !goja.IsUndefined(c.Arguments[0]) && !goja.IsNull(c.Arguments[0]) {
				enc = strings.ToLower(strings.TrimSpace(c.Arguments[0].String()))
			}
			switch enc {
			case "hex":
				return sb.vm.ToValue(hex.EncodeToString(sum))
			case "base64":
				return sb.vm.ToValue(base64.StdEncoding.EncodeToString(sum))
			default:
				panic(sb.vm.NewGoError(fmt.Errorf("unsupported digest encoding %q", enc)))
			}
		})
		return hashObj
	})
	return obj
}

type PublicSuiteReport struct {
	Regression []TestCaseResult
	Public     []TestCaseResult
	Passed     int
	Failed     int
	Total      int
}

func RunWorkspacePublicTests(wsRoot string) (PublicSuiteReport, error) {
	absDir, err := filepath.Abs(wsRoot)
	if err != nil {
		return PublicSuiteReport{}, fmt.Errorf("invalid workspace dir: %w", err)
	}
	var rep PublicSuiteReport
	for idx, suite := range workspacePublicTestSuites {
		results, runErr := RunTestFile(absDir, suite)
		if runErr != nil {
			results = []TestCaseResult{{
				Suite:  suite,
				Name:   "<error>",
				Passed: false,
				Error:  runErr.Error(),
			}}
		}
		if idx == 0 {
			rep.Regression = results
		} else {
			rep.Public = results
		}
		for _, tc := range results {
			rep.Total++
			if tc.Passed {
				rep.Passed++
			} else {
				rep.Failed++
			}
		}
	}
	return rep, nil
}

func runAgentBenchTestCLI(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet(AgentBenchTestCLIFlag, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "Workspace directory containing tests/")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "unexpected argument: %s\n", fs.Arg(0))
		return 2
	}

	rep, err := RunWorkspacePublicTests(*dir)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "agent-bench test error: %v\n", err)
		return 1
	}

	printSuite := func(name string, cases []TestCaseResult) {
		_, _ = fmt.Fprintf(stdout, "=== Suite: %s ===\n", name)
		for _, tc := range cases {
			if tc.Passed {
				_, _ = fmt.Fprintf(stdout, "  [PASS] %s (%dms)\n", tc.Name, tc.DurationMs)
			} else {
				_, _ = fmt.Fprintf(stdout, "  [FAIL] %s (%dms)\n", tc.Name, tc.DurationMs)
				for _, line := range strings.Split(tc.Error, "\n") {
					_, _ = fmt.Fprintf(stdout, "         %s\n", line)
				}
			}
			for _, outLine := range tc.Stdout {
				_, _ = fmt.Fprintf(stdout, "         [stdout] %s\n", outLine)
			}
			for _, errLine := range tc.Stderr {
				_, _ = fmt.Fprintf(stdout, "         [stderr] %s\n", errLine)
			}
		}
	}

	printSuite(workspacePublicTestSuites[0], rep.Regression)
	printSuite(workspacePublicTestSuites[1], rep.Public)
	_, _ = fmt.Fprintf(stdout, "\nSummary: %d/%d passed, %d failed\n", rep.Passed, rep.Total, rep.Failed)
	if rep.Failed > 0 {
		return 1
	}
	return 0
}

func MaybeHandleTestCLI(args []string) {
	if len(args) < 2 || args[1] != AgentBenchTestCLIFlag {
		return
	}
	os.Exit(runAgentBenchTestCLI(args[2:], os.Stdout, os.Stderr))
}
