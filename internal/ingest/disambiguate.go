package ingest

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/lonegunmanb/erya/internal/domain"
)

const (
	maxExistingEntitySummaries = 100
	maxCandidateWikis          = 12
	maxAncestorImportDepth     = 8
	maxCandidateSearchQueries  = 8
)

// EntitySummary is a compact description of an existing catalog entity passed
// to the extraction prompt for entity reuse and disambiguation.
type EntitySummary struct {
	EntityID       string
	ObjectKind     domain.ObjectKind
	OwnerSpacePath string
}

// SpaceContext is the read-only control-plane context gathered before any
// extraction prompt is assembled.
type SpaceContext struct {
	Catalog           domain.CatalogState
	BaseSpace         domain.SpaceState
	AncestorOntology  []domain.OntologyLayer
	EffectiveOntology domain.EffectiveOntology
	ExistingEntities  []EntitySummary
	CandidateWikis    []BaseWikiSnapshot
}

// SourceMaterial is one fetched input document handed to the harness.
type SourceMaterial struct {
	Source         IngestSource
	Text           string
	AttachmentPath string
	FetchedTitle   string
	FetchedURL     string
	UploadedBlobID string
	Binary         bool
}

// PromptInput carries every deterministic input used to assemble the harness
// extraction prompt.
type PromptInput struct {
	Spec          IngestTaskSpec
	Space         SpaceContext
	Materials     []SourceMaterial
	ExistingWikis []BaseWikiSnapshot
}

// LoadSpaceContext gathers the target space's effective ontology, raw state,
// existing entity summaries, and base catalog for one ingest task.
func LoadSpaceContext(ctx context.Context, client *Client, spec IngestTaskSpec) (SpaceContext, error) {
	catalogResp, err := client.GetCatalog(ctx)
	if err != nil {
		return SpaceContext{}, fmt.Errorf("ingest: load catalog: %w", err)
	}
	localOntology, err := client.GetSpaceOntology(ctx, spec.SpacePath)
	if err != nil {
		return SpaceContext{}, fmt.Errorf("ingest: load space ontology: %w", err)
	}
	rawState, err := client.GetSpaceRawState(ctx, spec.SpacePath)
	if err != nil {
		return SpaceContext{}, fmt.Errorf("ingest: load space raw state: %w", err)
	}
	ancestors, err := collectAncestorOntologies(ctx, client, catalogResp.Catalog, spec.SpacePath)
	if err != nil {
		return SpaceContext{}, err
	}
	baseSpace := rawState
	baseSpace.Ontology = localOntology
	effective := domain.ResolveEffectiveOntology(ancestors, localOntology, nil, "")
	return SpaceContext{
		Catalog:           catalogResp.Catalog,
		BaseSpace:         baseSpace,
		AncestorOntology:  ancestors,
		EffectiveOntology: effective,
		ExistingEntities:  collectExistingEntities(catalogResp.Catalog, spec.SpacePath),
	}, nil
}

func collectAncestorOntologies(ctx context.Context, client *Client, catalog domain.CatalogState, spacePath string) ([]domain.OntologyLayer, error) {
	type queueEntry struct {
		path  string
		depth int
	}
	visited := map[string]bool{spacePath: true}
	queue := make([]queueEntry, 0)
	enqueueImports := func(parent string, depth int) {
		node, ok := catalog.Spaces[parent]
		if !ok || depth >= maxAncestorImportDepth {
			return
		}
		imports := append([]domain.PackageImport(nil), node.Imports...)
		sort.SliceStable(imports, func(i, j int) bool { return imports[i].SpacePath < imports[j].SpacePath })
		for _, imp := range imports {
			importPath := strings.TrimSpace(imp.SpacePath)
			if importPath == "" || visited[importPath] {
				continue
			}
			visited[importPath] = true
			queue = append(queue, queueEntry{path: importPath, depth: depth + 1})
		}
	}
	enqueueImports(spacePath, 0)
	layers := make([]domain.OntologyLayer, 0)
	for len(queue) > 0 {
		entry := queue[0]
		queue = queue[1:]
		layer, err := client.GetSpaceOntology(ctx, entry.path)
		if err != nil {
			if IsNotFound(err) || IsClientError(err) {
				continue
			}
			return nil, fmt.Errorf("ingest: load imported ontology %q: %w", entry.path, err)
		}
		layers = append(layers, layer)
		enqueueImports(entry.path, entry.depth)
	}
	return layers, nil
}

func collectExistingEntities(catalog domain.CatalogState, spacePath string) []EntitySummary {
	ids := make([]string, 0, len(catalog.EntityRegistry))
	for id, meta := range catalog.EntityRegistry {
		if meta.Archived || meta.OwnerSpacePath != spacePath {
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if len(ids) > maxExistingEntitySummaries {
		ids = ids[:maxExistingEntitySummaries]
	}
	out := make([]EntitySummary, 0, len(ids))
	for _, id := range ids {
		meta := catalog.EntityRegistry[id]
		out = append(out, EntitySummary{
			EntityID:       id,
			ObjectKind:     meta.EffectiveObjectKind(),
			OwnerSpacePath: meta.OwnerSpacePath,
		})
	}
	return out
}

// CandidateSearchQueries derives deterministic search terms from the task spec
// and fetched materials.
func CandidateSearchQueries(spec IngestTaskSpec, materials []SourceMaterial) []string {
	seen := make(map[string]bool)
	queries := make([]string, 0)
	add := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || seen[strings.ToLower(trimmed)] || len(queries) >= maxCandidateSearchQueries {
			return
		}
		seen[strings.ToLower(trimmed)] = true
		queries = append(queries, trimmed)
	}
	add(spec.BatchTitle)
	for _, material := range materials {
		if material.Source.Filename != "" {
			base := path.Base(strings.ReplaceAll(material.Source.Filename, "\\", "/"))
			ext := path.Ext(base)
			add(strings.TrimSuffix(base, ext))
		}
		add(material.FetchedTitle)
		add(firstMarkdownHeading(material.Text))
	}
	return queries
}

// GatherCandidateWikis searches the target space and loads candidate existing
// wiki documents as BaseWikiSnapshot values.
func GatherCandidateWikis(ctx context.Context, client *Client, spec IngestTaskSpec, queries []string) ([]BaseWikiSnapshot, error) {
	seen := make(map[string]bool)
	entityIDs := make([]string, 0)
	for _, query := range queries {
		resp, err := client.Search(ctx, query, spec.SpacePath, defaultSearchLimit)
		if err != nil {
			return nil, fmt.Errorf("ingest: search candidates for %q: %w", query, err)
		}
		for _, hit := range resp.Hits {
			entityID := strings.TrimSpace(hit.EntityID)
			if entityID == "" || seen[entityID] {
				continue
			}
			seen[entityID] = true
			entityIDs = append(entityIDs, entityID)
			if len(entityIDs) >= maxCandidateWikis {
				break
			}
		}
		if len(entityIDs) >= maxCandidateWikis {
			break
		}
	}
	sort.Strings(entityIDs)
	out := make([]BaseWikiSnapshot, 0, len(entityIDs))
	for _, entityID := range entityIDs {
		wiki, err := client.GetWiki(ctx, entityID)
		if err != nil {
			if IsNotFound(err) {
				continue
			}
			return nil, fmt.Errorf("ingest: load candidate wiki %q: %w", entityID, err)
		}
		version := wiki.Version
		if version == 0 {
			version = 1
		}
		out = append(out, BaseWikiSnapshot{
			EntityID:        entityID,
			BaseVersion:     version,
			ContentMarkdown: wiki.ContentMarkdown,
		})
	}
	return out, nil
}

// CollectIRReferencedEntityIDs lists every entity ID referenced by an
// extraction IR so the executor can resolve all required base wiki snapshots.
func CollectIRReferencedEntityIDs(ir ExtractionIR) []string {
	seen := make(map[string]bool)
	ids := make([]string, 0)
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	for _, ent := range ir.Entities {
		add(ent.EntityID)
		for _, target := range ent.PossiblySameTargets {
			add(target)
		}
	}
	for _, claim := range ir.Claims {
		for _, arg := range claim.Args {
			add(arg.EntityID)
		}
	}
	for _, rel := range ir.Relations {
		add(rel.SubjectEntityID)
		add(rel.TargetEntityID)
	}
	sort.Strings(ids)
	return ids
}

// ResolveBaseWikis ensures every local existing catalog entity referenced by
// the IR has a matching BaseWikiSnapshot.
func ResolveBaseWikis(ctx context.Context, client *Client, catalog domain.CatalogState, spacePath string, entityIDs []string, existing map[string]BaseWikiSnapshot) error {
	if existing == nil {
		existing = make(map[string]BaseWikiSnapshot)
	}
	sorted := append([]string(nil), entityIDs...)
	sort.Strings(sorted)
	for _, entityID := range sorted {
		if _, ok := existing[entityID]; ok {
			continue
		}
		meta, ok := catalog.EntityRegistry[entityID]
		if !ok || meta.Archived || meta.OwnerSpacePath != spacePath {
			continue
		}
		wiki, err := client.GetWiki(ctx, entityID)
		if err != nil {
			if IsNotFound(err) {
				continue
			}
			return fmt.Errorf("ingest: load base wiki %q: %w", entityID, err)
		}
		version := wiki.Version
		if version == 0 {
			version = 1
		}
		existing[entityID] = BaseWikiSnapshot{
			EntityID:        entityID,
			BaseVersion:     version,
			ContentMarkdown: wiki.ContentMarkdown,
		}
	}
	return nil
}

// BuildExtractionPrompt assembles the deterministic, ontology-aware prompt
// handed to the extraction harness.
func BuildExtractionPrompt(input PromptInput) string {
	var b strings.Builder
	b.WriteString("# Erya Knowledge Extraction Task\n\n")
	b.WriteString("You extract structured knowledge from the provided materials for an Erya ontology space.\n\n")
	b.WriteString("## Task\n")
	fmt.Fprintf(&b, "- task_id: %s\n", input.Spec.TaskID)
	fmt.Fprintf(&b, "- space_path: %s\n", input.Spec.SpacePath)
	fmt.Fprintf(&b, "- mode: %s\n", input.Spec.Mode)
	if strings.TrimSpace(input.Spec.BatchTitle) != "" {
		fmt.Fprintf(&b, "- batch_title: %s\n", input.Spec.BatchTitle)
	}
	b.WriteString("\n## Effective Ontology (reuse strictly; synonym suppression)\n")
	writeOntologyPrompt(&b, input.Space.EffectiveOntology)
	b.WriteString("\n## Existing Entities In Target Space\n")
	if len(input.Space.ExistingEntities) == 0 {
		b.WriteString("- (none)\n")
	} else {
		for _, ent := range input.Space.ExistingEntities {
			fmt.Fprintf(&b, "- %s (object_kind: %s)\n", ent.EntityID, ent.ObjectKind)
		}
	}
	writeCandidateWikis(&b, input)
	writePromptMaterials(&b, input.Materials)
	b.WriteString("\n## Mandatory Rules\n")
	b.WriteString("1. First tight, then loose: reuse existing predicates and entity kinds whenever they can express the fact. NEVER invent near-synonym predicates or duplicate entity kinds.\n")
	b.WriteString("2. Entity reuse: prefer existing EntityIDs from the catalog or candidate wiki entries. Use action APPEND_EXISTING only for an existing EntityID.\n")
	b.WriteString("3. Ambiguous mentions: when unsure whether a name refers to an existing entity, use action AMBIGUOUS_MENTION with surface_text and possibly_same_targets. NEVER emit NEW_ENTITY for an ambiguous name.\n")
	b.WriteString("4. New ontology terms/rules: propose a new term or rule ONLY when the existing effective ontology cannot express the statement. Every proposal requires human review.\n")
	b.WriteString("5. Never fetch external URLs yourself; only use the materials provided above.\n")
	b.WriteString("6. Never include credentials, tokens, or sensitive values in the output.\n")
	writeExtractionOutputContract(&b)
	return b.String()
}

func writeCandidateWikis(b *strings.Builder, input PromptInput) {
	b.WriteString("\n## Candidate Existing Wiki Entries\n")
	wikis := input.ExistingWikis
	if len(wikis) == 0 {
		wikis = input.Space.CandidateWikis
	}
	if len(wikis) == 0 {
		b.WriteString("- (none)\n")
		return
	}
	for _, wiki := range wikis {
		fmt.Fprintf(b, "\n### %s (base_version=%d)\n", wiki.EntityID, wiki.BaseVersion)
		b.WriteString("````markdown\n")
		b.WriteString(wiki.ContentMarkdown)
		b.WriteString("\n````\n")
	}
}

func writePromptMaterials(b *strings.Builder, materials []SourceMaterial) {
	b.WriteString("\n## Materials\n")
	for _, material := range materials {
		fmt.Fprintf(b, "\n### Source %s\n", material.Source.SourceID)
		if material.Source.Filename != "" {
			fmt.Fprintf(b, "- filename: %s\n", material.Source.Filename)
		}
		if material.Source.BlobID != "" {
			fmt.Fprintf(b, "- blob_id: %s\n", material.Source.BlobID)
		}
		if material.Source.ExternalURL != "" {
			b.WriteString("- source_type: fetched_external (URL fetched by the executor; echo source_id only)\n")
		}
		if material.UploadedBlobID != "" {
			fmt.Fprintf(b, "- fetched_markdown_blob_id: %s\n", material.UploadedBlobID)
		}
		if material.FetchedTitle != "" {
			fmt.Fprintf(b, "- fetched_title: %s\n", material.FetchedTitle)
		}
		if material.AttachmentPath != "" {
			fmt.Fprintf(b, "- local_attachment_path: %s\n", material.AttachmentPath)
		}
		if material.Binary {
			b.WriteString("- content: binary attachment; inspect the local attachment path if tooling is available.\n")
			continue
		}
		b.WriteString("- content:\n")
		b.WriteString("````text\n")
		b.WriteString(material.Text)
		b.WriteString("\n````\n")
	}
}

func writeExtractionOutputContract(b *strings.Builder) {
	b.WriteString("\n## Output Contract\n")
	b.WriteString("Return ONLY one JSON object with exact field names:\n")
	b.WriteString(`{
  "sources": [{"source_id": "string", "source_kind": "DIRECT_RECORD|FIRSTHAND_WITNESS|HEARSAY_REPOST", "blob_id": "string?", "external_url": "string?", "excerpt": "non-empty string", "timestamps": [{"label": "string", "offset_sec": 0}]?}],
  "entities": [{"action": "NEW_ENTITY|APPEND_EXISTING|AMBIGUOUS_MENTION", "entity_id": "string?", "surface_text": "string?", "object_kind": "string?", "entity_kind": "string?", "source_ref": "string?", "possibly_same_targets": ["string"]?}],
  "claims": [{"predicate": "string", "args": [{"entity_id": "string?" , "scalar": "string?"}], "polarity": "SUPPORT|REFUTE", "source_ref": "string", "excerpt": "non-empty string", "timestamps": [{"label": "string", "offset_sec": 0}]?}],
  "relations": [{"predicate": "string", "dir": "->|<-", "polarity": "SUPPORT|REFUTE", "subject_entity_id": "string?", "target_space_path": "string?", "target_entity_id": "string", "source_ref": "string", "excerpt": "non-empty string"}],
  "proposed_terms": [{"name": "string", "kind": "ENTITY_KIND|PREDICATE", "roles": [{"name": "string", "entity_kind": "string"}]?, "lifecycle": "ACTIVE", "origin_space": "string", "version": 1}],
  "proposed_rules": [{"id": "string", "mangle_clause": "string", "head_predicate": "string", "head_arity": 1, "lifecycle": "ACTIVE", "origin_space": "string", "version": 1}]
}
`)
	b.WriteString("For fetched_external materials, omit both blob_id and external_url; the executor reconciles the source back to its original task provenance by source_id. For blob_id materials, echo blob_id and omit external_url. Every source_id from the task materials must appear exactly once.\n")
}

func writeOntologyPrompt(b *strings.Builder, onto domain.EffectiveOntology) {
	b.WriteString("### Entity Kinds\n")
	entityKinds := make([]string, 0)
	predicates := make([]string, 0)
	for name, term := range onto.Terms {
		switch term.Kind {
		case domain.TermEntityKind:
			entityKinds = append(entityKinds, name)
		case domain.TermPredicate:
			predicates = append(predicates, name)
		}
	}
	sort.Strings(entityKinds)
	sort.Strings(predicates)
	if len(entityKinds) == 0 {
		b.WriteString("- (none)\n")
	} else {
		for _, name := range entityKinds {
			term := onto.Terms[name]
			fmt.Fprintf(b, "- %s (lifecycle=%s, origin=%s)\n", name, term.Lifecycle, term.OriginSpace)
		}
	}
	b.WriteString("### Predicates\n")
	if len(predicates) == 0 {
		b.WriteString("- (none)\n")
	} else {
		for _, name := range predicates {
			term := onto.Terms[name]
			parts := make([]string, 0, len(term.Roles))
			for i, role := range term.Roles {
				parts = append(parts, fmt.Sprintf("%d:%s(%s)", i, role.Name, role.EntityKind))
			}
			fmt.Fprintf(b, "- %s (arity=%d roles=[%s])\n", name, len(term.Roles), strings.Join(parts, ", "))
		}
	}
	b.WriteString("### Rules\n")
	if len(onto.Rules) == 0 {
		b.WriteString("- (none)\n")
		return
	}
	ids := make([]string, 0, len(onto.Rules))
	for id := range onto.Rules {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		rule := onto.Rules[id]
		fmt.Fprintf(b, "- %s: head=%s/%d clause=%s\n", id, rule.HeadPredicate, rule.HeadArity, rule.MangleClause)
	}
}

// BuildRepairPrompt appends the eval diagnostics to the base extraction prompt
// for the single allowed self-repair round.
func BuildRepairPrompt(basePrompt, diagnostics string) string {
	var b strings.Builder
	b.WriteString(basePrompt)
	b.WriteString("\n\n## Self-Check Diagnostics (repair round)\n")
	b.WriteString("The previous extraction failed the overlay eval self-check with these diagnostics:\n")
	b.WriteString(diagnostics)
	b.WriteString("\nFix every diagnostic and return the COMPLETE corrected ExtractionIR JSON object. Never fetch external URLs; use only the provided materials.\n")
	return b.String()
}

// FormatEvalDiagnostics renders eval diagnostics deterministically.
func FormatEvalDiagnostics(diags []EvalDiagnostic, evalErr error) string {
	var b strings.Builder
	if evalErr != nil {
		fmt.Fprintf(&b, "- eval request error: %s\n", evalErr.Error())
	}
	for _, diag := range diags {
		fmt.Fprintf(&b, "- code=%s item_key=%s rule_id=%s predicate=%s message=%s\n",
			diag.Code, diag.ItemKey, diag.RuleID, diag.Predicate, diag.Message)
	}
	if b.Len() == 0 {
		b.WriteString("- overlay eval failed\n")
	}
	return b.String()
}

// IsExternalSource reports whether the source must be fetched Go-side.
func IsExternalSource(src IngestSource) bool {
	return strings.TrimSpace(src.ExternalURL) != ""
}

// ValidateSourceMaterial verifies each source selects exactly one backing
// resource.
func ValidateSourceMaterial(src IngestSource) error {
	hasBlob := strings.TrimSpace(src.BlobID) != ""
	hasURL := strings.TrimSpace(src.ExternalURL) != ""
	if hasBlob == hasURL {
		return fmt.Errorf("%w: source %q must set exactly one of blob_id or external_url", domain.ErrInvalidInput, src.SourceID)
	}
	return nil
}
