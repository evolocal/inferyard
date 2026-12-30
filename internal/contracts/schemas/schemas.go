package schemas

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"inferyard/internal/contracts/jsonschema"
	embeddedschemas "inferyard/internal/embedded/schemas"
)

const Draft202012SchemaURI = "https://json-schema.org/draft/2020-12/schema"

var ExportedSchemas = []string{
	"agent_interaction_result",
	"bundle",
	"config_input",
	"engine_check",
	"engine_verified",
	"manifest",
	"matrix_plan",
	"matrix_summary",
	"model_catalog",
	"model_evidence",
	"security_policy",
	"serve_plan",
	"studio_report",
}

func RawBytes(name string) ([]byte, error) {
	if !slices.Contains(ExportedSchemas, name) {
		return nil, fmt.Errorf("unknown schema %q", name)
	}
	raw, err := fs.ReadFile(embeddedschemas.FS(), "schemas/"+name+".schema.json")
	if err != nil {
		return nil, fmt.Errorf("read embedded schema %s: %w", name, err)
	}
	return raw, nil
}

func Compile(name string) (*jsonschema.Schema, error) {
	raw, err := RawBytes(name)
	if err != nil {
		return nil, err
	}
	return CompileBytes("urn:inferyard:schema:"+name, raw)
}

func CompileBytes(url string, raw []byte) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("parse schema %s: %w", url, err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(url, doc); err != nil {
		return nil, fmt.Errorf("add schema resource %s: %w", url, err)
	}
	sch, err := c.Compile(url)
	if err != nil {
		return nil, fmt.Errorf("compile schema %s: %w", url, err)
	}
	return sch, nil
}

func ValidateJSONFile(schemaRef, jsonPath string) error {
	sch, err := compileSchemaRef(schemaRef)
	if err != nil {
		return err
	}
	rawDoc, err := os.ReadFile(jsonPath)
	if err != nil {
		return fmt.Errorf("read document %s: %w", jsonPath, err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(rawDoc))
	if err != nil {
		return fmt.Errorf("parse document %s: %w", jsonPath, err)
	}
	if err := sch.Validate(doc); err != nil {
		return fmt.Errorf("schema validation failed for %s: %w", jsonPath, err)
	}
	return nil
}

type localFileLoader struct{}

func (localFileLoader) Load(rawURL string) (any, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "file" {
		return nil, fmt.Errorf("external schema reference %q is not allowed", rawURL)
	}
	p := filepath.FromSlash(u.Path)
	if len(p) >= 3 && p[0] == filepath.Separator && p[2] == ':' {
		p = p[1:]
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("read referenced schema %s: %w", p, err)
	}
	return jsonschema.UnmarshalJSON(bytes.NewReader(raw))
}

func fileURLFromPath(absPath string) string {
	slashed := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String()
}

func compileSchemaRef(schemaRef string) (*jsonschema.Schema, error) {
	if slices.Contains(ExportedSchemas, schemaRef) {
		return Compile(schemaRef)
	}
	absPath, err := filepath.Abs(schemaRef)
	if err != nil {
		return nil, fmt.Errorf("resolve schema %s: %w", schemaRef, err)
	}
	raw, err := os.ReadFile(absPath)
	if err != nil {
		return nil, fmt.Errorf("read schema %s: %w", schemaRef, err)
	}
	schemaURL := fileURLFromPath(absPath)
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("parse schema %s: %w", schemaURL, err)
	}
	c := jsonschema.NewCompiler()
	c.UseLoader(localFileLoader{})
	if err := c.AddResource(schemaURL, doc); err != nil {
		return nil, fmt.Errorf("add schema resource %s: %w", schemaURL, err)
	}
	sch, err := c.Compile(schemaURL)
	if err != nil {
		return nil, fmt.Errorf("compile schema %s: %w", schemaURL, err)
	}
	return sch, nil
}

func ValidateDir(targetDir string) ([]string, error) {
	expected := make(map[string]struct{}, len(ExportedSchemas))
	for _, name := range ExportedSchemas {
		expected[name+".schema.json"] = struct{}{}
	}
	issues, err := findObsoleteSchemas(targetDir, expected)
	if err != nil {
		return nil, err
	}
	for _, name := range ExportedSchemas {
		rel := name + ".schema.json"
		raw, readErr := os.ReadFile(filepath.Join(targetDir, rel))
		if os.IsNotExist(readErr) {
			issues = append(issues, rel)
			continue
		}
		if readErr != nil {
			return nil, fmt.Errorf("read schema %s: %w", rel, readErr)
		}
		if err := validateSchemaFormat(name, raw); err != nil {
			return nil, err
		}
	}
	sort.Strings(issues)
	return issues, nil
}

func CheckParity(targetDir string) ([]string, error) {
	issues, err := ValidateDir(targetDir)
	if err != nil || len(issues) > 0 {
		return issues, err
	}
	for _, name := range ExportedSchemas {
		rel := name + ".schema.json"
		embeddedRaw, err := RawBytes(name)
		if err != nil {
			return nil, err
		}
		diskRaw, err := os.ReadFile(filepath.Join(targetDir, rel))
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(diskRaw, embeddedRaw) {
			issues = append(issues, rel)
		}
	}
	sort.Strings(issues)
	return issues, nil
}

func validateSchemaFormat(name string, raw []byte) error {
	if _, err := CompileBytes("urn:inferyard:schema:"+name, raw); err != nil {
		return err
	}
	if !bytes.HasSuffix(raw, []byte("\n")) {
		return fmt.Errorf("schema %s missing trailing newline", name)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return fmt.Errorf("schema %s invalid JSON object: %w", name, err)
	}
	schemaURI, _ := obj["$schema"].(string)
	schemaID, _ := obj["$id"].(string)
	if strings.TrimSpace(schemaURI) != Draft202012SchemaURI {
		return fmt.Errorf("schema %s must declare $schema %q, got %q", name, Draft202012SchemaURI, schemaURI)
	}
	if strings.TrimSpace(schemaID) == "" {
		return fmt.Errorf("schema %s missing $id", name)
	}
	return nil
}

func findObsoleteSchemas(targetDir string, expected map[string]struct{}) ([]string, error) {
	if _, err := os.Stat(targetDir); os.IsNotExist(err) {
		return nil, nil
	}
	var obsolete []string
	err := filepath.WalkDir(targetDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".schema.json") {
			return nil
		}
		rel, err := filepath.Rel(targetDir, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if _, ok := expected[relSlash]; !ok {
			obsolete = append(obsolete, relSlash)
		}
		return nil
	})
	sort.Strings(obsolete)
	return obsolete, err
}
