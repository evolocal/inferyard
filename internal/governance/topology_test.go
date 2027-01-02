package governance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"inferyard/internal/catalog"
	"inferyard/internal/clientconnect"
	"inferyard/internal/community"
	"inferyard/internal/contracts/jsonschema"
	"inferyard/internal/enginecatalog"
	"inferyard/internal/provisioning"
)

type topologyDocument struct {
	SchemaVersion      int                      `json:"schema_version"`
	System             string                   `json:"system"`
	Repository         string                   `json:"repository"`
	Nodes              []topologyNode           `json:"nodes"`
	Edges              []topologyEdge           `json:"edges"`
	Deployments        []topologyDeployment     `json:"deployments"`
	CrossRepoContracts []topologyCrossRepoEntry `json:"cross_repo_contracts"`
}

type topologyNode struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"`
	Runtime    string   `json:"runtime"`
	Exposure   string   `json:"exposure"`
	Endpoints  []string `json:"endpoints"`
	SourceRefs []string `json:"source_refs"`
}

type topologyEdge struct {
	ID           string   `json:"id"`
	From         string   `json:"from"`
	To           string   `json:"to"`
	Protocol     string   `json:"protocol"`
	Auth         string   `json:"auth"`
	DataContract string   `json:"data_contract"`
	SourceRefs   []string `json:"source_refs"`
}

type topologyDeployment struct {
	ID         string   `json:"id"`
	Mode       string   `json:"mode"`
	Trigger    string   `json:"trigger"`
	Target     string   `json:"target"`
	Workflows  []string `json:"workflows"`
	SourceRefs []string `json:"source_refs"`
}

type topologyCrossRepoEntry struct {
	ID               string   `json:"id"`
	Producer         string   `json:"producer"`
	Consumer         string   `json:"consumer"`
	Endpoint         string   `json:"endpoint"`
	ArtifactContract string   `json:"artifact_contract"`
	SourceRefs       []string `json:"source_refs"`
}

func loadAndValidateTopology(t *testing.T, root string) topologyDocument {
	t.Helper()
	schemaPath := filepath.Join(root, "topology", "topology.schema.json")
	topoPath := filepath.Join(root, "topology", "topology.json")

	schemaRaw, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatalf("read topology schema: %v", err)
	}
	schemaDoc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemaRaw))
	if err != nil {
		t.Fatalf("decode topology schema: %v", err)
	}
	compiler := jsonschema.NewCompiler()
	const schemaURI = "urn:evolocal:schema:v1:topology"
	if err := compiler.AddResource(schemaURI, schemaDoc); err != nil {
		t.Fatalf("add topology schema resource: %v", err)
	}
	sch, err := compiler.Compile(schemaURI)
	if err != nil {
		t.Fatalf("compile topology schema: %v", err)
	}

	topoRaw, err := os.ReadFile(topoPath)
	if err != nil {
		t.Fatalf("read topology.json: %v", err)
	}
	valDoc, err := jsonschema.UnmarshalJSON(bytes.NewReader(topoRaw))
	if err != nil {
		t.Fatalf("decode topology.json: %v", err)
	}
	if err := sch.Validate(valDoc); err != nil {
		t.Fatalf("topology.json schema validation failed: %v", err)
	}

	var doc topologyDocument
	if err := json.Unmarshal(topoRaw, &doc); err != nil {
		t.Fatalf("unmarshal topology.json: %v", err)
	}
	return doc
}

func extractGoConsts(t *testing.T, filePath string) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filePath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", filePath, err)
	}
	consts := make(map[string]string)
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok {
					continue
				}
				switch lit.Kind {
				case token.STRING:
					if unq, err := strconv.Unquote(lit.Value); err == nil {
						consts[name.Name] = unq
					}
				case token.INT:
					consts[name.Name] = lit.Value
				}
			}
		}
	}
	return consts
}

func assertUniqueStrings(t *testing.T, owner, field string, items []string) {
	t.Helper()
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if seen[item] {
			t.Errorf("%s has duplicate %s entry %q", owner, field, item)
		}
		seen[item] = true
	}
}

func assertFilesExist(t *testing.T, root, owner string, refs []string) {
	t.Helper()
	for _, ref := range refs {
		full := filepath.Join(root, filepath.FromSlash(ref))
		info, err := os.Stat(full)
		if err != nil || info.IsDir() {
			t.Errorf("%s references missing or non-file path %q", owner, ref)
		}
	}
}

func TestTopologySchemaAndReferentialIntegrity(t *testing.T) {
	root := repoRoot(t)
	doc := loadAndValidateTopology(t, root)

	if doc.Repository != "evolocal/inferyard" {
		t.Fatalf("topology repository = %q, want evolocal/inferyard", doc.Repository)
	}

	nodesByID := make(map[string]topologyNode, len(doc.Nodes))
	for _, n := range doc.Nodes {
		if _, dup := nodesByID[n.ID]; dup {
			t.Errorf("duplicate node id %q", n.ID)
		}
		nodesByID[n.ID] = n
		assertUniqueStrings(t, "node:"+n.ID, "endpoints", n.Endpoints)
		assertUniqueStrings(t, "node:"+n.ID, "source_refs", n.SourceRefs)
		assertFilesExist(t, root, "node:"+n.ID, n.SourceRefs)
	}

	seenEdges := make(map[string]bool, len(doc.Edges))
	for _, e := range doc.Edges {
		if seenEdges[e.ID] {
			t.Errorf("duplicate edge id %q", e.ID)
		}
		seenEdges[e.ID] = true
		if _, ok := nodesByID[e.From]; !ok {
			t.Errorf("edge %q references unknown from node %q", e.ID, e.From)
		}
		if _, ok := nodesByID[e.To]; !ok {
			t.Errorf("edge %q references unknown to node %q", e.ID, e.To)
		}
		assertUniqueStrings(t, "edge:"+e.ID, "source_refs", e.SourceRefs)
		assertFilesExist(t, root, "edge:"+e.ID, e.SourceRefs)
	}

	seenDeps := make(map[string]bool, len(doc.Deployments))
	for _, d := range doc.Deployments {
		if seenDeps[d.ID] {
			t.Errorf("duplicate deployment id %q", d.ID)
		}
		seenDeps[d.ID] = true
		assertUniqueStrings(t, "deployment:"+d.ID, "workflows", d.Workflows)
		assertUniqueStrings(t, "deployment:"+d.ID, "source_refs", d.SourceRefs)
		assertFilesExist(t, root, "deployment:"+d.ID, d.Workflows)
		assertFilesExist(t, root, "deployment:"+d.ID, d.SourceRefs)
	}

	seenContracts := make(map[string]bool, len(doc.CrossRepoContracts))
	for _, c := range doc.CrossRepoContracts {
		if seenContracts[c.ID] {
			t.Errorf("duplicate cross_repo_contract id %q", c.ID)
		}
		seenContracts[c.ID] = true
		assertUniqueStrings(t, "contract:"+c.ID, "source_refs", c.SourceRefs)
		assertFilesExist(t, root, "contract:"+c.ID, c.SourceRefs)
	}
}

func TestTopologyBidirectionalDriftAgainstCodeAndWorkflows(t *testing.T) {
	root := repoRoot(t)
	doc := loadAndValidateTopology(t, root)

	nodesByID := make(map[string]topologyNode, len(doc.Nodes))
	for _, n := range doc.Nodes {
		nodesByID[n.ID] = n
	}
	contractsByID := make(map[string]topologyCrossRepoEntry, len(doc.CrossRepoContracts))
	for _, c := range doc.CrossRepoContracts {
		contractsByID[c.ID] = c
	}

	wfEntries, err := os.ReadDir(filepath.Join(root, ".github", "workflows"))
	if err != nil {
		t.Fatalf("read .github/workflows: %v", err)
	}
	var diskWorkflows []string
	for _, ent := range wfEntries {
		if !ent.IsDir() && (strings.HasSuffix(ent.Name(), ".yml") || strings.HasSuffix(ent.Name(), ".yaml")) {
			diskWorkflows = append(diskWorkflows, ".github/workflows/"+ent.Name())
		}
	}
	slices.Sort(diskWorkflows)

	var topoWorkflows []string
	for _, d := range doc.Deployments {
		topoWorkflows = append(topoWorkflows, d.Workflows...)
	}
	slices.Sort(topoWorkflows)
	if !slices.Equal(diskWorkflows, topoWorkflows) {
		t.Fatalf("workflow coverage drift:\n  disk:     %v\n  topology: %v", diskWorkflows, topoWorkflows)
	}

	r2Node, ok := nodesByID["r2-updates-cdn"]
	if !ok {
		t.Fatal("missing r2-updates-cdn node")
	}
	r2MirrorBase := strings.TrimRight(provisioning.DefaultEngineMirrorBase, "/")
	for _, ep := range r2Node.Endpoints {
		if !strings.HasPrefix(ep, r2MirrorBase+"/") {
			t.Errorf("r2-updates-cdn endpoint %q does not match provisioning.DefaultEngineMirrorBase %q", ep, r2MirrorBase)
		}
	}

	maintConsts := extractGoConsts(t, filepath.Join(root, "cmd", "inferyard", "maintenance.go"))
	updateConsts := extractGoConsts(t, filepath.Join(root, "studio", "internal", "core", "update.go"))
	for label, endpoint := range map[string]string{
		"catalog.DefaultBundleURL":           catalog.DefaultBundleURL,
		"enginecatalog.DefaultVerifiedFeed":  enginecatalog.DefaultVerifiedFeedURL,
		"maintenance.defaultUpdateManifest":  maintConsts["defaultUpdateManifestURL"],
		"maintenance.defaultUpdateR2Base":    maintConsts["defaultUpdateR2DownloadBase"],
		"studio.update.defaultUpdateAPIURL":  updateConsts["defaultUpdateAPIURL"],
	} {
		if endpoint == "" || !slices.Contains(r2Node.Endpoints, endpoint) {
			t.Errorf("%s = %q not declared in topology r2-updates-cdn endpoints %v", label, endpoint, r2Node.Endpoints)
		}
	}

	ghNode, ok := nodesByID["github-releases"]
	if !ok {
		t.Fatal("missing github-releases node")
	}
	for label, endpoint := range map[string]string{
		"maintenance.defaultUpdateFallbackURL": maintConsts["defaultUpdateFallbackURL"],
		"studio.update.defaultFallbackAPIURL":  updateConsts["defaultFallbackUpdateAPIURL"],
		"studio.update.DefaultReleasesURL":     updateConsts["DefaultReleasesURL"],
	} {
		if endpoint == "" || !slices.Contains(ghNode.Endpoints, endpoint) {
			t.Errorf("%s = %q not declared in topology github-releases endpoints %v", label, endpoint, ghNode.Endpoints)
		}
	}

	webNode, ok := nodesByID["evolocal-community-website"]
	if !ok || !slices.Contains(webNode.Endpoints, community.DefaultWebsiteURL) {
		t.Errorf("community.DefaultWebsiteURL %q missing from evolocal-community-website node", community.DefaultWebsiteURL)
	}
	if ok && webNode.Runtime != "cloudflare-workers" {
		t.Errorf("evolocal-community-website runtime = %q, want cloudflare-workers", webNode.Runtime)
	}

	var supaSrcBuf strings.Builder
	for _, name := range []string{"supabase.go", "feedback.go"} {
		raw, err := os.ReadFile(filepath.Join(root, "internal", "community", name))
		if err != nil {
			t.Fatalf("read internal/community/%s: %v", name, err)
		}
		supaSrcBuf.Write(raw)
		supaSrcBuf.WriteByte('\n')
	}
	supaSrc := supaSrcBuf.String()
	supaNode, ok := nodesByID["supabase-community-functions"]
	if !ok {
		t.Fatal("missing supabase-community-functions node")
	}
	for _, ep := range []string{
		"/functions/v1/inferyard-submit",
		"/functions/v1/inferyard-feedback",
		"/functions/v1/public-benchmarks",
		"/auth/v1/authorize",
		"/auth/v1/token",
		"/auth/v1/user",
		"/rest/v1/public_community_aggregates",
		"/rest/v1/rpc/ensure_my_profile",
	} {
		if !strings.Contains(supaSrc, ep) {
			t.Errorf("internal/community/{supabase,feedback}.go missing expected endpoint %q", ep)
		}
		if !slices.Contains(supaNode.Endpoints, ep) {
			t.Errorf("supabase-community-functions node missing endpoint %q", ep)
		}
	}
	for _, ep := range []string{
		"/rest/v1/public_benchmark_submissions",
		"/rest/v1/public_benchmark_svgs",
		"/rest/v1/public_user_profiles",
		"/rest/v1/user_profiles",
		"/rest/v1/benchmark_submissions",
		"/rest/v1/feedback_tickets",
		"/rest/v1/rpc/withdraw_submission",
		"/rest/v1/rpc/delete_withdrawn_submission",
		"/rest/v1/rpc/close_my_feedback_ticket",
		"/storage/v1/object/authenticated/" + community.FeedbackAttachmentsBucket,
	} {
		if !slices.Contains(supaNode.Endpoints, ep) {
			t.Errorf("supabase-community-functions node missing endpoint %q", ep)
		}
	}

	svcConsts := extractGoConsts(t, filepath.Join(root, "studio", "internal", "core", "services.go"))
	wantDefPort := strconv.Itoa(clientconnect.DefaultGatewayPort)
	wantMaxPort := strconv.Itoa(clientconnect.MaxGatewayPort)
	if svcConsts["LocalGatewayDefaultPort"] != wantDefPort || svcConsts["localGatewayMaxPort"] != wantMaxPort {
		t.Errorf("gateway port drift between clientconnect (%s..%s) and studio services (%s..%s)",
			wantDefPort, wantMaxPort, svcConsts["LocalGatewayDefaultPort"], svcConsts["localGatewayMaxPort"])
	}
	gwNode, ok := nodesByID["inferyard-local-gateway"]
	wantGatewayEP := fmt.Sprintf("http://127.0.0.1:%d..%d/v1", clientconnect.DefaultGatewayPort, clientconnect.MaxGatewayPort)
	if !ok || !slices.Contains(gwNode.Endpoints, wantGatewayEP) {
		t.Errorf("inferyard-local-gateway node missing expected endpoint %q", wantGatewayEP)
	}
	if ok && !slices.Contains(gwNode.SourceRefs, "internal/proxy/gateway_bridge.go") {
		t.Errorf("inferyard-local-gateway node missing source_ref internal/proxy/gateway_bridge.go")
	}

	proxyNode, ok := nodesByID["inferyard-observability-proxy"]
	if !ok {
		t.Fatal("missing inferyard-observability-proxy node")
	}
	if proxyNode.Exposure != "loopback" || !slices.Contains(proxyNode.Endpoints, "http://127.0.0.1:0/v1") {
		t.Errorf("inferyard-observability-proxy node = (%q, %v), want loopback with http://127.0.0.1:0/v1", proxyNode.Exposure, proxyNode.Endpoints)
	}
	proxySrvRaw, err := os.ReadFile(filepath.Join(root, "internal", "proxy", "server.go"))
	if err != nil {
		t.Fatalf("read internal/proxy/server.go: %v", err)
	}
	if !strings.Contains(string(proxySrvRaw), `"127.0.0.1:0"`) {
		t.Errorf("internal/proxy/server.go no longer binds loopback 127.0.0.1:0")
	}
	edgesByID := make(map[string]topologyEdge, len(doc.Edges))
	for _, e := range doc.Edges {
		edgesByID[e.ID] = e
	}
	if e, exists := edgesByID["agent-bench-to-observability-proxy"]; !exists || e.To != "inferyard-observability-proxy" || e.Auth != "bearer_secret" {
		t.Errorf("edge agent-bench-to-observability-proxy = %+v, want to=inferyard-observability-proxy auth=bearer_secret", e)
	}
	if e, exists := edgesByID["observability-proxy-to-engines"]; !exists || e.From != "inferyard-observability-proxy" || e.To != "local-inference-engines" {
		t.Errorf("edge observability-proxy-to-engines = %+v, want from=inferyard-observability-proxy to=local-inference-engines", e)
	}
	svcRaw, err := os.ReadFile(filepath.Join(root, "studio", "internal", "core", "services.go"))
	if err != nil {
		t.Fatalf("read studio/internal/core/services.go: %v", err)
	}
	if !strings.Contains(string(svcRaw), "proxy.NewResponsesGatewayBridge(") {
		t.Errorf("studio/internal/core/services.go missing proxy.NewResponsesGatewayBridge wiring")
	}

	pubCatRaw, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "publish-catalog.yml"))
	if err != nil {
		t.Fatalf("read publish-catalog.yml: %v", err)
	}
	pubCat := string(pubCatRaw)
	for _, needle := range []string{
		"WEBSITE_REPO: evolocal/website",
		"WEBSITE_WORKFLOW: deploy-static.yml",
		"/dispatches",
		"catalog/v1/catalog.bundle.json",
		"catalog/v1/catalog-meta.json",
	} {
		if !strings.Contains(pubCat, needle) {
			t.Errorf("publish-catalog.yml missing expected contract token %q", needle)
		}
	}

	syncRaw, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "sync-r2-engines.yml"))
	if err != nil {
		t.Fatalf("read sync-r2-engines.yml: %v", err)
	}
	syncStr := string(syncRaw)
	for _, needle := range []string{"tools/sync_r2_engines.py", "--soft-gb", "--hard-gb"} {
		if !strings.Contains(syncStr, needle) {
			t.Errorf("sync-r2-engines.yml missing R2 budget gate token %q", needle)
		}
	}
	budgetRaw, err := os.ReadFile(filepath.Join(root, "tools", "r2_account_budget.py"))
	if err != nil {
		t.Fatalf("read tools/r2_account_budget.py: %v", err)
	}
	for _, needle := range []string{"DEFAULT_SOFT_LIMIT_GB", "DEFAULT_HARD_LIMIT_GB"} {
		if !strings.Contains(string(budgetRaw), needle) {
			t.Errorf("tools/r2_account_budget.py missing budget constant %q", needle)
		}
	}

	requiredContracts := map[string][2]string{
		"r2-official-catalog-bundle":            {catalog.DefaultBundleURL, "catalog-bundle.v1"},
		"r2-official-catalog-meta":              {r2MirrorBase + "/catalog/v1/catalog-meta.json", catalog.BundleMetaDefinition},
		"r2-inferyard-release-manifest":         {maintConsts["defaultUpdateManifestURL"], "inferyard-release-manifest.v1"},
		"catalog-publish-triggers-website-deploy": {"https://api.github.com/repos/evolocal/website/actions/workflows/deploy-static.yml/dispatches", "github-workflow-dispatch.v1"},
		"supabase-community-benchmark-submit":   {"/functions/v1/inferyard-submit", community.SubmissionSchemaVersion},
		"supabase-community-feedback":           {"/functions/v1/inferyard-feedback", community.FeedbackSchemaVersion},
		"supabase-public-benchmarks":            {"/functions/v1/public-benchmarks", "public-benchmarks.v1"},
	}
	for id, want := range requiredContracts {
		entry, exists := contractsByID[id]
		if !exists {
			t.Errorf("missing canonical cross_repo_contract %q", id)
			continue
		}
		if entry.Endpoint != want[0] || entry.ArtifactContract != want[1] {
			t.Errorf("cross_repo_contract %q = (%q, %q), want (%q, %q)", id, entry.Endpoint, entry.ArtifactContract, want[0], want[1])
		}
	}
}
