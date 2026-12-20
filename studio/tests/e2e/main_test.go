package e2e

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const fakeEngineModeMarker = ".inferyard-fake-mode"

type fakeServerOpts struct {
	host, port, modelPath, alias, tmplFile string
	nCtx                                   int64
}

func parseFakeServerOpts(args []string, defaultPort string, defaultCtx int64) fakeServerOpts {
	o := fakeServerOpts{host: "127.0.0.1", port: defaultPort, nCtx: defaultCtx}
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "--host":
			o.host, i = args[i+1], i+1
		case "--port":
			o.port, i = args[i+1], i+1
		case "-m", "--model":
			o.modelPath, i = args[i+1], i+1
		case "--alias", "--served-model-name":
			o.alias, i = args[i+1], i+1
		case "-c", "--ctx-size", "--context-length", "--max-model-len":
			o.nCtx, _ = strconv.ParseInt(args[i+1], 10, 64)
			i++
		case "--chat-template-file":
			o.tmplFile, i = args[i+1], i+1
		}
	}
	return o
}

func fakeModeBesideExecutable() string {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(exe), fakeEngineModeMarker))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func stageFakeEngineBinary(t *testing.T, dst, mode string) {
	t.Helper()
	testBin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	copyExecutableFile(t, testBin, dst)
	if err := os.WriteFile(filepath.Join(filepath.Dir(dst), fakeEngineModeMarker), []byte(mode+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMain(m *testing.M) {
	if os.Getenv("INFERYARD_E2E_ECHO") == "1" {
		serveRemoteNodeEchoServer()
		return
	}
	args, sidecarMode := os.Args[1:], fakeModeBesideExecutable()
	if sidecarMode == "node" || os.Getenv("INFERYARD_E2E_NODE_FAKE") == "1" {
		serveNodeFakeEngine(args)
		return
	}
	if sidecarMode == "standalone" || os.Getenv("INFERYARD_E2E_STANDALONE_FAKE") == "1" {
		serveStandaloneFakeEngine(args)
		return
	}
	for i, a := range args {
		if a == "--params-file" && i+1 < len(args) {
			serveFakeEngine(args[i+1])
			return
		}
	}
	code := m.Run()
	cleanupSharedInferyarddBinary()
	cleanupSharedCLIBinary()
	os.Exit(code)
}
