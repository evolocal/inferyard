package enginecatalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"inferyard/internal/contracts/schemas"
	"inferyard/internal/embedded"
)

// DefaultVerifiedFeedURL is the published R2 URL for the verified engine catalog.
const DefaultVerifiedFeedURL = "https://updates.evolocal.ai/engines/verified.json"

type (
	VerifiedCatalog struct {
		SchemaVersion  int                     `json:"schema_version"`
		GeneratedAt    string                  `json:"generated_at"`
		MirrorBase     string                  `json:"mirror_base"`
		SharedRuntimes map[string]Artifact     `json:"shared_runtimes"`
		Engines        map[string]EngineFamily `json:"engines"`

		byTrack       map[string]trackRef
		byBuildID     map[string]buildRef
		byArtifactURL map[string]Artifact
		byBuildURL    map[string]buildRef
		tier2         []Artifact
	}

	EngineFamily struct {
		ID          string          `json:"id"`
		Name        string          `json:"name"`
		ModelFormat string          `json:"model_format"`
		HomepageURL string          `json:"homepage_url"`
		ReleasesURL string          `json:"releases_url"`
		Releases    []EngineRelease `json:"releases"`
	}

	EngineRelease struct {
		Track               string         `json:"track"`
		ID                  string         `json:"id"`
		Version             string         `json:"version"`
		Revision            string         `json:"revision"`
		Distribution        string         `json:"distribution"`
		Channel             string         `json:"channel"`
		Recommended         bool           `json:"recommended,omitempty"`
		ReleaseURL          string         `json:"release_url"`
		FeedBaseURL         string         `json:"feed_base_url,omitempty"`
		MinInferYardVersion string         `json:"min_inferyard_version"`
		Upstream            UpstreamSource `json:"upstream"`
		Source              *Artifact      `json:"source,omitempty"`
		Verification        Verification   `json:"verification"`
		Builds              []EngineBuild  `json:"builds"`
	}

	UpstreamSource struct {
		Kind            string   `json:"kind"`
		Repo            string   `json:"repo,omitempty"`
		CompanionRepo   string   `json:"companion_repo,omitempty"`
		Package         string   `json:"package,omitempty"`
		Companions      []string `json:"companions,omitempty"`
		AllowPrerelease bool     `json:"allow_prerelease,omitempty"`
	}

	Verification struct {
		Status          string        `json:"status"`
		VerifiedAt      string        `json:"verified_at"`
		RequiredTargets []string      `json:"required_targets"`
		OptionalTargets []string      `json:"optional_targets,omitempty"`
		Attestations    []Attestation `json:"attestations"`
	}

	Attestation struct {
		Target         string            `json:"target"`
		Status         string            `json:"status"`
		OS             string            `json:"os,omitempty"`
		Arch           string            `json:"arch,omitempty"`
		GPU            string            `json:"gpu,omitempty"`
		Model          string            `json:"model,omitempty"`
		ArtifactSHA256 string            `json:"artifact_sha256,omitempty"`
		TokPerSec      *float64          `json:"tok_per_sec,omitempty"`
		ElapsedS       float64           `json:"elapsed_s,omitempty"`
		TestedAt       string            `json:"tested_at"`
		Runner         string            `json:"runner"`
		Stages         map[string]string `json:"stages"`
	}

	EngineBuild struct {
		ID          string       `json:"id"`
		Platform    string       `json:"platform"`
		Variant     string       `json:"variant"`
		Backend     string       `json:"backend,omitempty"`
		GPUSeries   string       `json:"gpu_series,omitempty"`
		AcquireMode string       `json:"acquire_mode"`
		AutoInstall bool         `json:"auto_install"`
		Profile     string       `json:"profile,omitempty"`
		FeedURL     string       `json:"feed_url,omitempty"`
		Title       string       `json:"title,omitempty"`
		Artifacts   []Artifact   `json:"artifacts,omitempty"`
		RuntimeRefs []string     `json:"runtime_refs,omitempty"`
		ManagedVenv *ManagedVenv `json:"managed_venv,omitempty"`
	}

	ManagedVenv struct {
		Python            string   `json:"python"`
		Packages          []string `json:"packages,omitempty"`
		CompanionPackages []string `json:"companion_packages,omitempty"`
		MinMLXVLMVersion  string   `json:"min_mlx_vlm_version,omitempty"`
	}

	Artifact struct {
		ID          string `json:"id"`
		Family      string `json:"family"`
		ReleaseID   string `json:"release_id"`
		Platform    string `json:"platform"`
		Role        string `json:"role"`
		Label       string `json:"label,omitempty"`
		Version     string `json:"version,omitempty"`
		Filename    string `json:"filename"`
		URL         string `json:"url"`
		SHA256      string `json:"sha256"`
		Bytes       int64  `json:"bytes"`
		Tier2Mirror bool   `json:"tier2_mirror"`
		Commit      string `json:"commit,omitempty"`
	}

	trackRef struct {
		family  EngineFamily
		release EngineRelease
	}
	buildRef struct {
		family  EngineFamily
		release EngineRelease
		build   EngineBuild
	}
)

var (
	embeddedOnce    sync.Once
	embeddedCatalog *VerifiedCatalog

	schemaOnce     sync.Once
	compiledSchema *jsonschema.Schema
	schemaErr      error

	liveMu      sync.RWMutex
	liveCatalog *VerifiedCatalog

	canonicalFamilyOrder = []string{
		"llama-cpp",
		"mlx-lm",
		"omlx",
		"vllm",
		"strata",
		"polystrata",
		"ninfer",
	}
	canonicalRuntimeOrder = []string{
		"windows-cuda-12.4-cudart",
		"linux-cuda-12.8-cudart",
		"linux-cuda-12.8-cublas",
	}
	requiredTrackIDs = []string{
		"llama-cpp-upstream",
		"llama-cpp-prism",
		"llama-cpp-prism-win",
		"mlx-lm",
		"omlx",
		"vllm",
		"polystrata",
		"strata",
		"ninfer",
	}
)

func getCompiledSchema() (*jsonschema.Schema, error) {
	schemaOnce.Do(func() {
		compiledSchema, schemaErr = schemas.Compile("engine_verified")
	})
	return compiledSchema, schemaErr
}

// Parse validates raw UTF-8 JSON against engine_verified.schema.json and builds lookup indexes.
func Parse(raw []byte) (*VerifiedCatalog, error) {
	sch, err := getCompiledSchema()
	if err != nil {
		return nil, fmt.Errorf("compile engine_verified schema: %w", err)
	}
	valDoc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decode verified engine catalog JSON: %w", err)
	}
	if err := sch.Validate(valDoc); err != nil {
		return nil, fmt.Errorf("validate verified engine catalog: %w", err)
	}
	var cat VerifiedCatalog
	if err := json.Unmarshal(raw, &cat); err != nil {
		return nil, fmt.Errorf("unmarshal verified engine catalog: %w", err)
	}
	if err := cat.buildIndex(); err != nil {
		return nil, err
	}
	return &cat, nil
}

// Embedded returns the compile-time embedded verified engine catalog.
func Embedded() *VerifiedCatalog {
	embeddedOnce.Do(func() {
		cat, err := Parse(embedded.VerifiedEnginesJSON())
		if err != nil {
			panic("enginecatalog: invalid embedded engines/verified.json: " + err.Error())
		}
		embeddedCatalog = cat
	})
	return embeddedCatalog
}

// Active returns the live verified catalog if updated from the remote feed, otherwise Embedded().
func Active() *VerifiedCatalog {
	liveMu.RLock()
	cat := liveCatalog
	liveMu.RUnlock()
	if cat != nil {
		return cat
	}
	return Embedded()
}

// SetLive installs a validated remote verified catalog as the active catalog (nil resets to Embedded).
func SetLive(cat *VerifiedCatalog) {
	liveMu.Lock()
	liveCatalog = cat
	liveMu.Unlock()
}

func (c *VerifiedCatalog) buildIndex() error {
	c.byTrack = make(map[string]trackRef)
	c.byBuildID = make(map[string]buildRef)
	c.byArtifactURL = make(map[string]Artifact)
	c.byBuildURL = make(map[string]buildRef)
	c.tier2 = nil

	seenTier2ID := make(map[string]bool)
	seenTier2Key := make(map[string]bool)
	recordArtifact := func(a Artifact) error {
		a.SHA256 = strings.ToLower(strings.TrimSpace(a.SHA256))
		c.byArtifactURL[a.URL] = a
		if !a.Tier2Mirror {
			return nil
		}
		if seenTier2ID[a.ID] {
			return fmt.Errorf("duplicate tier2 artifact id %q", a.ID)
		}
		key := a.SHA256 + "/" + a.Filename
		if seenTier2Key[key] {
			return fmt.Errorf("duplicate tier2 blob key %q", key)
		}
		seenTier2ID[a.ID] = true
		seenTier2Key[key] = true
		c.tier2 = append(c.tier2, a)
		return nil
	}

	familyKeys := orderedKeys(c.Engines, canonicalFamilyOrder)
	for _, fk := range familyKeys {
		fam := c.Engines[fk]
		if fam.ID != fk {
			return fmt.Errorf("engine family key %q mismatches id %q", fk, fam.ID)
		}
		for _, rel := range fam.Releases {
			if _, dup := c.byTrack[rel.Track]; dup {
				return fmt.Errorf("duplicate release track %q", rel.Track)
			}
			c.byTrack[rel.Track] = trackRef{family: fam, release: rel}
			if rel.Source != nil {
				if err := recordArtifact(*rel.Source); err != nil {
					return err
				}
			}
			for _, b := range rel.Builds {
				if _, dup := c.byBuildID[b.ID]; dup {
					return fmt.Errorf("duplicate build id %q", b.ID)
				}
				for _, ref := range b.RuntimeRefs {
					if _, ok := c.SharedRuntimes[ref]; !ok {
						return fmt.Errorf("build %q references unknown shared_runtime %q", b.ID, ref)
					}
				}
				bref := buildRef{family: fam, release: rel, build: b}
				c.byBuildID[b.ID] = bref
				for idx, a := range b.Artifacts {
					if err := recordArtifact(a); err != nil {
						return err
					}
					if idx == 0 {
						c.byBuildURL[a.URL] = bref
					}
				}
			}
		}
	}

	runtimeKeys := orderedKeys(c.SharedRuntimes, canonicalRuntimeOrder)
	for _, rk := range runtimeKeys {
		if err := recordArtifact(c.SharedRuntimes[rk]); err != nil {
			return err
		}
	}
	for _, trackID := range requiredTrackIDs {
		if _, ok := c.byTrack[trackID]; !ok {
			return fmt.Errorf("missing required engine track %q", trackID)
		}
	}
	return nil
}

// FilterCompatible returns a copy of c where any release failing isCompatible falls back
// to the corresponding track in fallback (typically Embedded()).
func (c *VerifiedCatalog) FilterCompatible(fallback *VerifiedCatalog, isCompatible func(minVer string) bool) (*VerifiedCatalog, error) {
	if c == nil || fallback == nil || isCompatible == nil {
		return c, nil
	}
	filtered := &VerifiedCatalog{
		SchemaVersion:  c.SchemaVersion,
		GeneratedAt:    c.GeneratedAt,
		MirrorBase:     c.MirrorBase,
		SharedRuntimes: make(map[string]Artifact, len(c.SharedRuntimes)+len(fallback.SharedRuntimes)),
		Engines:        make(map[string]EngineFamily, len(c.Engines)),
	}
	for k, rt := range fallback.SharedRuntimes {
		filtered.SharedRuntimes[k] = rt
	}
	for k, rt := range c.SharedRuntimes {
		filtered.SharedRuntimes[k] = rt
	}
	for fk, fam := range c.Engines {
		outRels := make([]EngineRelease, 0, len(fam.Releases))
		for _, rel := range fam.Releases {
			if isCompatible(rel.MinInferYardVersion) {
				outRels = append(outRels, rel)
				continue
			}
			if _, fbRel, ok := fallback.Track(rel.Track); ok {
				outRels = append(outRels, fbRel)
				for _, b := range fbRel.Builds {
					for _, ref := range b.RuntimeRefs {
						if fbRT, hasRT := fallback.SharedRuntimes[ref]; hasRT {
							filtered.SharedRuntimes[ref] = fbRT
						}
					}
				}
			}
		}
		famCopy := fam
		famCopy.Releases = outRels
		filtered.Engines[fk] = famCopy
	}
	if err := filtered.buildIndex(); err != nil {
		return nil, err
	}
	return filtered, nil
}

func orderedKeys[V any](m map[string]V, preferred []string) []string {
	out := make([]string, 0, len(m))
	seen := make(map[string]bool, len(m))
	for _, k := range preferred {
		if _, ok := m[k]; ok {
			out = append(out, k)
			seen[k] = true
		}
	}
	var rest []string
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	slices.Sort(rest)
	return append(out, rest...)
}

func (c *VerifiedCatalog) Track(trackID string) (EngineFamily, EngineRelease, bool) {
	ref, ok := c.byTrack[trackID]
	return ref.family, ref.release, ok
}

func (c *VerifiedCatalog) MustTrack(trackID string) (EngineFamily, EngineRelease) {
	fam, rel, ok := c.Track(trackID)
	if !ok {
		panic("enginecatalog: missing required track " + trackID)
	}
	return fam, rel
}

func (c *VerifiedCatalog) Family(familyID string) (EngineFamily, bool) {
	fam, ok := c.Engines[familyID]
	return fam, ok
}

func (c *VerifiedCatalog) BuildByID(buildID string) (EngineFamily, EngineRelease, EngineBuild, bool) {
	ref, ok := c.byBuildID[buildID]
	return ref.family, ref.release, ref.build, ok
}

func (c *VerifiedCatalog) BuildByURL(rawURL string) (EngineFamily, EngineRelease, EngineBuild, bool) {
	ref, ok := c.byBuildURL[strings.TrimSpace(rawURL)]
	return ref.family, ref.release, ref.build, ok
}

func (c *VerifiedCatalog) ArtifactByURL(rawURL string) (Artifact, bool) {
	a, ok := c.byArtifactURL[strings.TrimSpace(rawURL)]
	return a, ok
}

func (c *VerifiedCatalog) Runtime(ref string) (Artifact, bool) {
	a, ok := c.SharedRuntimes[ref]
	return a, ok
}

func (c *VerifiedCatalog) MustRuntime(ref string) Artifact {
	a, ok := c.SharedRuntimes[ref]
	if !ok {
		panic("enginecatalog: missing required shared_runtime " + ref)
	}
	return a
}

func (c *VerifiedCatalog) RuntimesForBuild(b EngineBuild) []Artifact {
	if len(b.RuntimeRefs) == 0 {
		return nil
	}
	out := make([]Artifact, 0, len(b.RuntimeRefs))
	for _, ref := range b.RuntimeRefs {
		if rt, ok := c.SharedRuntimes[ref]; ok {
			out = append(out, rt)
		}
	}
	return out
}

func (c *VerifiedCatalog) Tier2Artifacts() []Artifact {
	return slices.Clone(c.tier2)
}

func (b EngineBuild) WheelURLs() []string {
	var urls []string
	for _, a := range b.Artifacts {
		if a.Role == "wheel" {
			urls = append(urls, a.URL)
		}
	}
	return urls
}

func (b EngineBuild) PrimaryArtifact() (Artifact, bool) {
	if len(b.Artifacts) == 0 {
		return Artifact{}, false
	}
	return b.Artifacts[0], true
}

func (r EngineRelease) FindBuild(platform, backend string) (EngineBuild, bool) {
	for _, b := range r.Builds {
		if b.Platform == platform && (backend == "" || b.Backend == backend) {
			return b, true
		}
	}
	return EngineBuild{}, false
}

func (r EngineRelease) FindBuildByGPUSeries(platform, series string) (EngineBuild, bool) {
	for _, b := range r.Builds {
		if b.Platform == platform && b.GPUSeries == series {
			return b, true
		}
	}
	return EngineBuild{}, false
}
