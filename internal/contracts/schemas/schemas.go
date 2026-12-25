package schemas

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	embeddedschemas "inferyard/internal/embedded/schemas"
)

// Draft202012SchemaURI is the required JSON Schema meta-schema URI for all managed contracts.
const Draft202012SchemaURI = "https://json-schema.org/draft/2020-12/schema"

// ExportedSchemas lists the external JSON Schema contracts in canonical sorted order.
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
	"serve_plan",
	"studio_report",
}

// RawBytes returns the embedded UTF-8 JSON Schema document bytes for name.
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

// Compile compiles the named Draft 2020-12 schema for runtime validation.
func Compile(name string) (*jsonschema.Schema, error) {
	raw, err := RawBytes(name)
	if err != nil {
		return nil, err
	}
	return CompileBytes("urn:inferyard:schema:"+name, raw)
}

// CompileBytes compiles raw JSON Schema bytes with Draft 2020-12 validation.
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

// ValidateJSONFile validates a JSON document on disk against either a named embedded
// schema (such as "studio_report") or a JSON Schema file path.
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

func compileSchemaRef(schemaRef string) (*jsonschema.Schema, error) {
	if slices.Contains(ExportedSchemas, schemaRef) {
		return Compile(schemaRef)
	}
	raw, err := os.ReadFile(schemaRef)
	if err != nil {
		return nil, fmt.Errorf("read schema %s: %w", schemaRef, err)
	}
	return CompileBytes("file://"+filepath.ToSlash(schemaRef), raw)
}

// ValidateDir verifies the 10 hand-maintained *.schema.json files inside targetDir
// directly from disk: exact file set, JSON syntax, trailing newline, required metadata,
// and Draft 2020-12 compilation. Returns any missing or unexpected schema filenames.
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

// CheckParity verifies targetDir on disk and ensures every file matches the
// compile-time embedded copy byte-for-byte.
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
