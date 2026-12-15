// Command osenv-tool exposes the examinee-only Plan B virtual OS tool surface.
// It intentionally does not import grading assertions or expected answers.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"inferyard/internal/osenv"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	sub := os.Args[1]
	args := os.Args[2:]
	switch sub {
	case "init":
		os.Exit(runInit(args))
	case "prompt":
		os.Exit(runPrompt(args))
	case "read_file":
		os.Exit(runReadFile(args))
	case "write_file":
		os.Exit(runWriteFile(args))
	case "list_dir":
		os.Exit(runListDir(args))
	case "run_command":
		os.Exit(runCommand(args))
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", sub)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "Usage: osenv-tool <prompt|read_file|write_file|list_dir|run_command|init> [flags]")
}

func runInit(args []string) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	caseName := fs.String("case", "", "sample case id or alias (windows|linux|macos)")
	sessionPath := fs.String("session", "", "output session JSON file path")
	if err := fs.Parse(args); err != nil || *caseName == "" || *sessionPath == "" {
		fmt.Fprintln(os.Stderr, "usage: osenv-tool init --case <windows|linux|macos> --session <path>")
		return 2
	}
	c, err := osenv.FindSamplePublicCase(*caseName)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	sess, err := osenv.NewSession(c)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := osenv.SaveSession(*sessionPath, sess); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("initialized %s (%s) -> %s\n", sess.CaseID, sess.OS, *sessionPath)
	return 0
}

func runPrompt(args []string) int {
	fs := flag.NewFlagSet("prompt", flag.ContinueOnError)
	sessionPath := fs.String("session", "", "session JSON file path")
	if err := fs.Parse(args); err != nil || *sessionPath == "" {
		fmt.Fprintln(os.Stderr, "usage: osenv-tool prompt --session <path>")
		return 2
	}
	sess, err := osenv.LoadSession(*sessionPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("=== Case: %s | OS: %s ===\n\n%s\n\nAvailable virtual commands:\n  %s\n",
		sess.CaseID, sess.OS, sess.Prompt, strings.Join(sess.AvailableCommands, ", "))
	return 0
}

func runReadFile(args []string) int {
	fs := flag.NewFlagSet("read_file", flag.ContinueOnError)
	sessionPath := fs.String("session", "", "session JSON file path")
	target := fs.String("path", "", "virtual file path")
	if err := fs.Parse(args); err != nil || *sessionPath == "" || *target == "" {
		fmt.Fprintln(os.Stderr, "usage: osenv-tool read_file --session <path> --path <virtual-path>")
		return 2
	}
	return execAndPrint(*sessionPath, "read_file", map[string]any{"path": *target})
}

func runWriteFile(args []string) int {
	fs := flag.NewFlagSet("write_file", flag.ContinueOnError)
	sessionPath := fs.String("session", "", "session JSON file path")
	target := fs.String("path", "", "virtual file path")
	content := fs.String("content", "", "file content")
	fromStdin := fs.Bool("stdin", false, "read file content from stdin")
	if err := fs.Parse(args); err != nil || *sessionPath == "" || *target == "" {
		fmt.Fprintln(os.Stderr, "usage: osenv-tool write_file --session <path> --path <virtual-path> (--content <text> | --stdin)")
		return 2
	}
	body := *content
	if *fromStdin {
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		body = string(raw)
	}
	return execAndPrint(*sessionPath, "write_file", map[string]any{"path": *target, "content": body})
}

func runListDir(args []string) int {
	fs := flag.NewFlagSet("list_dir", flag.ContinueOnError)
	sessionPath := fs.String("session", "", "session JSON file path")
	target := fs.String("path", "", "virtual directory path")
	if err := fs.Parse(args); err != nil || *sessionPath == "" {
		fmt.Fprintln(os.Stderr, "usage: osenv-tool list_dir --session <path> --path <virtual-dir>")
		return 2
	}
	return execAndPrint(*sessionPath, "list_dir", map[string]any{"path": *target})
}

func runCommand(args []string) int {
	fs := flag.NewFlagSet("run_command", flag.ContinueOnError)
	sessionPath := fs.String("session", "", "session JSON file path")
	cmdText := fs.String("cmd", "", "shell command to execute inside virtual OS")
	if err := fs.Parse(args); err != nil || *sessionPath == "" {
		fmt.Fprintln(os.Stderr, "usage: osenv-tool run_command --session <path> --cmd <command>")
		return 2
	}
	command := *cmdText
	if command == "" && fs.NArg() > 0 {
		command = strings.Join(fs.Args(), " ")
	}
	return execAndPrint(*sessionPath, "run_command", map[string]any{"command": command})
}

func execAndPrint(sessionPath, tool string, args map[string]any) int {
	sess, err := osenv.LoadSession(sessionPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	res := osenv.ExecuteTool(sess, tool, args)
	if err := osenv.SaveSession(sessionPath, sess); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	raw, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(raw))
	return 0
}
