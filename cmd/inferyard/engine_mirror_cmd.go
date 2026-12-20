package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/provisioning"
)

func runEngineMirrorManifest(args []string) int {
	fs := flag.NewFlagSet("engine mirror-manifest", flag.ContinueOnError)
	mirrorBaseFlag := fs.String("mirror-base", provisioning.DefaultEngineMirrorBase, "mirror base URL")
	outFlag := fs.String("out", "", "optional output JSON file path (writes to stdout if omitted)")
	if code, ok := parseFlagSet(fs, "engine mirror-manifest", args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError("engine mirror-manifest", "unexpected positional arguments")
	}
	base, ok := provisioning.ValidateEngineMirrorBase(*mirrorBaseFlag)
	if !ok {
		return emitArgumentError("engine mirror-manifest", "invalid --mirror-base URL")
	}
	manifest := provisioning.BuildTier2MirrorManifest(base)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(manifest); err != nil {
		return emitIOError("engine mirror-manifest", err)
	}
	if flagWasSet(fs, "out") {
		outPath := strings.TrimSpace(*outFlag)
		if outPath == "" {
			return emitArgumentError("engine mirror-manifest", "--out cannot be empty")
		}
		absOut, err := preserveLinkPath(outPath)
		if err != nil {
			return emitIOError("engine mirror-manifest", err)
		}
		if err := writeMirrorManifestFile(absOut, buf.Bytes()); err != nil {
			return emitIOError("engine mirror-manifest", err)
		}
		return exitOK
	}
	if _, err := os.Stdout.Write(buf.Bytes()); err != nil {
		return emitIOError("engine mirror-manifest", err)
	}
	return exitOK
}

func writeMirrorManifestFile(absPath string, data []byte) error {
	dir := filepath.Dir(absPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".engine-mirror-manifest-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, absPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
