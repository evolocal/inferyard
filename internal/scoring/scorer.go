package scoring

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"inferyard/internal/contracts/canonicaljson"
)

const (
	SchemaVersion   = 3
	ScorerVersion   = "phase2.v3"
	RevisionVersion = "phase2.v2"
	LegacyVersion   = "phase2.v1"
)

var (
	SupportedVersions = []string{ScorerVersion, RevisionVersion, LegacyVersion}
	ErrUnsupportedVer = errors.New("unsupported_rescore_version")

	supportedIdentities = map[string]string{
		ScorerVersion:   ScorerHash(ScorerVersion),
		RevisionVersion: ScorerHash(RevisionVersion),
		LegacyVersion:   ScorerHash(LegacyVersion),
	}
)

// ScorerHash computes sha256("inferyard.scorer:" + version) matching scoring.scorer_hash.
func ScorerHash(version string) string {
	if version == "" {
		version = ScorerVersion
	}
	sum := sha256.Sum256([]byte("inferyard.scorer:" + version))
	return hex.EncodeToString(sum[:])
}

func declaredLinePolicy(version string) bool {
	return version == ScorerVersion
}

type preparedCase struct {
	data       map[string]any
	validator  *jsonschema.Schema
	regexes    map[string]*CompiledRegex
	fieldOrder []string
}

// Context holds prepared cases for one command run.
// After Prepare completes, Identity, Score, and Missing are safe for concurrent use.
type Context struct {
	cases map[string]preparedCase
}

func NewContext() *Context {
	return &Context{
		cases: map[string]preparedCase{},
	}
}

func (c *Context) Identity(version string) (string, error) {
	if version == "" {
		version = ScorerVersion
	}
	id, ok := supportedIdentities[version]
	if !ok {
		return "", ErrUnsupportedVer
	}
	return id, nil
}

// PrepareBundleBytes parses a raw bundle JSON document and prepares all its cases
// while preserving JSON key insertion order for extraction rules.fields.
func (c *Context) PrepareBundleBytes(raw []byte) (map[string]any, error) {
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, err
	}
	doc, ok := parsed.(map[string]any)
	if !ok {
		return nil, errors.New("bundle root must be a JSON object")
	}
	fieldOrders := extractBundleFieldOrders(raw)
	rawCases, _ := doc["cases"].([]any)
	cases := make([]map[string]any, 0, len(rawCases))
	for _, rc := range rawCases {
		if cm, ok := rc.(map[string]any); ok {
			cases = append(cases, cm)
		}
	}
	if err := c.Prepare(cases); err != nil {
		return nil, err
	}
	for cid, order := range fieldOrders {
		if pc, ok := c.cases[cid]; ok {
			pc.fieldOrder = order
			c.cases[cid] = pc
		}
	}
	return doc, nil
}

// PrepareCaseBytes parses a single raw case JSON document and prepares it
// while preserving JSON key insertion order for extraction rules.fields.
func (c *Context) PrepareCaseBytes(caseRaw []byte) (map[string]any, error) {
	parsed, err := canonicaljson.ParseStrict(caseRaw)
	if err != nil {
		return nil, err
	}
	item, ok := parsed.(map[string]any)
	if !ok {
		return nil, errors.New("case must be a JSON object")
	}
	if err := c.Prepare([]map[string]any{item}); err != nil {
		return nil, err
	}
	if order := extractCaseFieldOrder(caseRaw); len(order) > 0 {
		cid := stringField(item, "case_id")
		if pc, ok := c.cases[cid]; ok {
			pc.fieldOrder = order
			c.cases[cid] = pc
		}
	}
	return item, nil
}

// Prepare compiles regexes and JSON Schemas for a list of bundle cases.
func (c *Context) Prepare(cases []map[string]any) error {
	for _, item := range cases {
		cid := stringField(item, "case_id")
		if cid == "" {
			return errors.New("case missing case_id")
		}
		var validator *jsonschema.Schema
		regexes := map[string]*CompiledRegex{}
		cat := stringField(item, "category")
		rules := mapField(item, "rules")
		if cat == "structured" {
			for _, path := range stringSliceField(rules, "fields") {
				if _, err := Pointer(rules["expected"], path); err != nil {
					return fmt.Errorf("case %s rules.fields %q: reference path absent", cid, path)
				}
			}
			sch, err := compileCaseSchema(cid, rules["json_schema"])
			if err != nil {
				return err
			}
			validator = sch
		} else if cat == "instruction" {
			if err := compileInstructionRegexes(cid, rules, regexes); err != nil {
				return err
			}
		}
		c.cases[cid] = preparedCase{data: item, validator: validator, regexes: regexes}
	}
	return nil
}

func compileCaseSchema(cid string, schObj any) (*jsonschema.Schema, error) {
	raw, err := canonicaljson.Marshal(schObj, canonicaljson.Options{})
	if err != nil {
		return nil, fmt.Errorf("marshal case %s json_schema: %w", cid, err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decode case %s json_schema: %w", cid, err)
	}
	comp := jsonschema.NewCompiler()
	url := "urn:inferyard:case:" + cid
	if err := comp.AddResource(url, doc); err != nil {
		return nil, fmt.Errorf("add case %s json_schema: %w", cid, err)
	}
	sch, err := comp.Compile(url)
	if err != nil {
		return nil, fmt.Errorf("compile case %s json_schema: %w", cid, err)
	}
	return sch, nil
}

func compileInstructionRegexes(cid string, rules map[string]any, dst map[string]*CompiledRegex) error {
	for _, key := range []string{"regex_matches", "regex_forbidden"} {
		for _, pat := range stringSliceField(rules, key) {
			if _, exists := dst[pat]; exists {
				continue
			}
			re, err := CompilePythonRegex(pat)
			if err != nil {
				return fmt.Errorf("case %s %s: %w", cid, key, err)
			}
			dst[pat] = re
		}
	}
	return nil
}

// Score evaluates a prepared case using the requested scorer version (phase2.v1/.v2/.v3).
func (c *Context) Score(caseID, answer string, policy map[string]any, version, finishReason string) (map[string]any, error) {
	if version == "" {
		version = ScorerVersion
	}
	verID, err := c.Identity(version)
	if err != nil {
		return nil, err
	}
	defaultID, err := c.Identity(ScorerVersion)
	if err != nil {
		return nil, err
	}
	pc, ok := c.cases[caseID]
	if !ok {
		return nil, fmt.Errorf("unknown case_id %q", caseID)
	}
	res, err := scorePrepared(pc, answer, policy, defaultID, declaredLinePolicy(version))
	if err != nil {
		return nil, err
	}
	markTruncated(res, stringField(pc.data, "category"), finishReason)
	if version != ScorerVersion {
		reviseResult(res, verID)
	}
	return res, nil
}

// Missing constructs an unscorable or not_applicable score record matching scoring.Context.missing.
func (c *Context) Missing(category, reason, version string) (map[string]any, error) {
	if version == "" {
		version = ScorerVersion
	}
	verID, err := c.Identity(version)
	if err != nil {
		return nil, err
	}
	defaultID, err := c.Identity(ScorerVersion)
	if err != nil {
		return nil, err
	}
	res := emptyResult(category, defaultID)
	if category == "performance" || category == "svg" {
		res["quality_state"] = "not_applicable"
	} else {
		res["quality_state"] = "unscorable"
	}
	res["content_ok"] = nil
	res["explanation"] = reason
	res["reason"] = reason
	if version != ScorerVersion {
		identifyResult(res, verID, version)
	}
	return res, nil
}

// ScoreCaseBytes scores a raw JSON case document while preserving extraction field
// declaration order identically to PrepareBundleBytes.
func ScoreCaseBytes(caseRaw []byte, answer string, policy map[string]any, version, finishReason string) (map[string]any, error) {
	ctx := NewContext()
	item, err := ctx.PrepareCaseBytes(caseRaw)
	if err != nil {
		return nil, err
	}
	return ctx.Score(stringField(item, "case_id"), answer, policy, version, finishReason)
}

func emptyResult(category, identity string) map[string]any {
	return map[string]any{
		"schema_version":     SchemaVersion,
		"category":           category,
		"scorer_id":          category + "." + ScorerVersion,
		"scorer_version":     ScorerVersion,
		"scorer_sha256":      identity,
		"quality_state":      "fail",
		"format_ok":          nil,
		"content_ok":         false,
		"rule_results":       []map[string]any{},
		"explanation":        "required_rule_failed",
		"reason":             nil,
		"json_parse_ok":      nil,
		"schema_ok":          nil,
		"field_results":      []map[string]any{},
		"constraint_results": []map[string]any{},
		"expected_label":     nil,
		"predicted_label":    nil,
	}
}

func identifyResult(res map[string]any, identity, version string) {
	res["scorer_id"] = stringField(res, "category") + "." + version
	res["scorer_version"] = version
	res["scorer_sha256"] = identity
}

// reviseResult mirrors scoring._revise verbatim (used for both phase2.v2 and phase2.v1 score()).
func reviseResult(res map[string]any, identity string) {
	if stringField(res, "category") == "math" {
		rr, _ := res["rule_results"].([]map[string]any)
		if len(rr) > 0 {
			numeric := copyMap(rr[0])
			numeric["rule"] = "numeric_tolerance_match"
			formatOK := res["format_ok"]
			formatBool, _ := formatOK.(bool)
			next := make([]map[string]any, 0, len(rr)+1)
			next = append(next, makeRule("numeric_unit_format", true, formatOK, formatBool))
			next = append(next, numeric)
			next = append(next, rr[1:]...)
			res["rule_results"] = next
		}
	}
	identifyResult(res, identity, RevisionVersion)
}

func markTruncated(res map[string]any, cat, finishReason string) {
	if cat != "performance" && cat != "svg" && finishReason == "length" {
		rr, _ := res["rule_results"].([]map[string]any)
		res["rule_results"] = append(rr, makeRule("complete_output", true, false, false))
		res["quality_state"] = "fail"
		res["content_ok"] = false
		res["explanation"] = "output_truncated"
	}
}

func scorePrepared(pc preparedCase, answer string, policy map[string]any, identity string, declaredLine bool) (map[string]any, error) {
	cat := stringField(pc.data, "category")
	res := emptyResult(cat, identity)
	switch cat {
	case "instruction", "extraction":
		if err := scoreRuleCategory(pc, answer, policy, res, declaredLine); err != nil {
			return nil, err
		}
	case "performance", "svg":
		res["quality_state"] = "not_applicable"
		res["content_ok"] = nil
		res["explanation"] = cat + "_task_without_quality_score"
	case "qa":
		scoreQA(pc.data, answer, res)
		finalizeStandardCategory(res)
	case "math":
		scoreMath(pc.data, answer, res)
		finalizeStandardCategory(res)
	case "classification":
		scoreClassification(pc.data, answer, res)
		finalizeStandardCategory(res)
	case "structured":
		scoreStructured(pc, answer, res)
		finalizeStandardCategory(res)
	case "os_windows", "os_linux", "os_macos":
		scoreOSOps(pc.data, answer, res)
	default:
		return nil, fmt.Errorf("unsupported category %q", cat)
	}
	return res, nil
}
