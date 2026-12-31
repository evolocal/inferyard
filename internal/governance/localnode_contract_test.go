package governance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

func TestTopologyLocalNodeSupervisionContract(t *testing.T) {
	root := repoRoot(t)
	doc := loadAndValidateTopology(t, root)

	nodesByID := make(map[string]topologyNode, len(doc.Nodes))
	for _, n := range doc.Nodes {
		nodesByID[n.ID] = n
	}
	lnNode, ok := nodesByID["inferyard-localnode"]
	if !ok {
		t.Fatal("topology.json missing inferyard-localnode node")
	}
	if lnNode.Kind != "daemon" || lnNode.Runtime != "go-localnode-daemon" || lnNode.Exposure != "loopback" {
		t.Errorf("inferyard-localnode metadata drift: %+v", lnNode)
	}
	if !slices.Contains(lnNode.Endpoints, "unix://~/.inferyard/node/node.sock") {
		t.Errorf("inferyard-localnode missing unix socket endpoint: %v", lnNode.Endpoints)
	}
	for _, ref := range []string{
		"internal/localnode/service.go",
		"internal/localnode/service_ops.go",
		"cmd/inferyard/localnode_serve.go",
		"studio/cmd/inferyardd/node.go",
	} {
		if !slices.Contains(lnNode.SourceRefs, ref) {
			t.Errorf("inferyard-localnode missing source_ref %q", ref)
		}
	}

	edgesByID := make(map[string]topologyEdge, len(doc.Edges))
	for _, e := range doc.Edges {
		edgesByID[e.ID] = e
	}
	wantEdges := map[string]struct {
		from, to, protocol, auth, contract string
	}{
		"cli-to-localnode": {
			from: "inferyard-cli", to: "inferyard-localnode",
			protocol: "unix_socket", auth: "local_socket", contract: "localnode-rpc.v1",
		},
		"studio-to-localnode": {
			from: "inferyard-studio", to: "inferyard-localnode",
			protocol: "unix_socket", auth: "local_socket", contract: "localnode-rpc.v1",
		},
		"localnode-to-engines": {
			from: "inferyard-localnode", to: "local-inference-engines",
			protocol: "http", auth: "none", contract: "openai-compatible-v1-health-and-unload",
		},
	}
	for id, want := range wantEdges {
		edge, exists := edgesByID[id]
		if !exists {
			t.Errorf("topology.json missing edge %q", id)
			continue
		}
		if edge.From != want.from || edge.To != want.to || edge.Protocol != want.protocol || edge.Auth != want.auth || edge.DataContract != want.contract {
			t.Errorf("edge %q = %+v, want %+v", id, edge, want)
		}
	}
}

func TestCLISupervisorsDoNotDirectlyInvokeExecCommand(t *testing.T) {
	root := repoRoot(t)
	targets := []string{
		"internal/matrix/supervisor.go",
		"internal/tuning/cli_autotune.go",
		"internal/tuning/localnode_probe.go",
	}
	for _, rel := range targets {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, abs, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		execAliases := map[string]bool{}
		for _, imp := range file.Imports {
			unq, err := strconv.Unquote(imp.Path.Value)
			if err != nil || unq != "os/exec" {
				continue
			}
			alias := "exec"
			if imp.Name != nil && imp.Name.Name != "" {
				alias = imp.Name.Name
			}
			execAliases[alias] = true
		}
		if len(execAliases) == 0 {
			continue
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			ident, ok := sel.X.(*ast.Ident)
			if !ok || !execAliases[ident.Name] {
				return true
			}
			if sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext" {
				pos := fset.Position(call.Pos())
				t.Errorf("%s:%d directly invokes %s.%s; CLI local engine supervision must route through internal/localnode",
					rel, pos.Line, ident.Name, sel.Sel.Name)
			}
			return true
		})
	}
}
