package collab_test

import (
	"encoding/json"
	"math/big"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/lonegunmanb/erya/internal/collab"
)

type stage7DiagnosticVector struct {
	Name            string
	Markdown        string
	Publishable     bool
	Diagnostics     []stage7ExpectedDiagnostic
	ControlMarkdown string                 `json:"control_markdown"`
	StateMachine    *collab.StateMachineIR `json:"state_machine"`
	Guards          map[string]collab.GuardConstraint
	GhostNodes      []string `json:"ghost_nodes"`
}

// Use a pointer in the golden file to distinguish an omitted offset from zero.
type stage7ExpectedDiagnostic struct {
	collab.PokaYokeDiagnostic
	Position struct {
		Line        int  `json:"line"`
		Col         int  `json:"col"`
		UTF16Offset *int `json:"utf16_offset"`
	} `json:"position"`
}

type stage7Corpus struct {
	Version int
	Parsing []struct {
		Name       string
		Markdown   string
		Primitives []struct {
			Kind      collab.PrimitiveKind
			Raw       string
			Text      string
			Reference *collab.StructuralReference
		}
		StateMachine *collab.StateMachineIR `json:"state_machine"`
	}
	Diagnostics []stage7DiagnosticVector
	Adversarial struct {
		Fences []struct {
			Language           string
			Markdown           string
			FencedTransitionID string `json:"fenced_transition_id"`
			FencedStateID      string `json:"fenced_state_id"`
		}
		CE09 struct {
			Base           string
			Reordered      string
			SemanticChange string `json:"semantic_change"`
		}
		Redaction struct {
			Markdown        string
			DeniedEntityIDs []string `json:"denied_entity_ids"`
			DeniedRules     []string `json:"denied_rules"`
			BodyCases       []struct {
				Name     string
				Markdown string
				Denied   string
			} `json:"body_cases"`
			ProcessReference struct {
				DocumentID   string `json:"document_id"`
				ProcessDefID string `json:"process_def_id"`
				Markdown     string
				PublicEdge   collab.StateMachineEdge `json:"public_edge"`
			} `json:"process_reference"`
		}
		SameName struct {
			Markdown string
			Name     string
		} `json:"same_name"`
	}
}

func loadStage7Corpus(t *testing.T) stage7Corpus {
	t.Helper()
	data, err := os.ReadFile("testdata/stage7_grammar_corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus stage7Corpus
	if err := json.Unmarshal(data, &corpus); err != nil {
		t.Fatalf("decode Stage 7 corpus: %v", err)
	}
	if corpus.Version != 1 || len(corpus.Parsing) != 4 || len(corpus.Diagnostics) == 0 {
		t.Fatal("Stage 7 corpus is missing a fixture group")
	}
	return corpus
}

func TestPokaYoke_ParseAndBackfill(t *testing.T) {
	t.Parallel()
	corpus := loadStage7Corpus(t)
	t.Run("parse_and_backfill_all_stage7_primitives_roundtrip", func(t *testing.T) {
		version1, version2 := corpus.Parsing[2], corpus.Parsing[3]
		if strings.Count(version1.Markdown, "process_def:leasing@1|") != 1 ||
			version2.Markdown != strings.Replace(version1.Markdown, "process_def:leasing@1|", "process_def:leasing@2|", 1) {
			t.Fatal("Article C version comparison must differ only in its binding version")
		}
		for _, tc := range corpus.Parsing {
			t.Run(tc.Name, func(t *testing.T) {
				t.Parallel()
				assertStage7FixtureHeading(t, tc.Markdown)
				if len(tc.Primitives) == 0 {
					t.Fatal("round trip fixture has no expected primitives")
				}
				for _, want := range tc.Primitives {
					if !strings.Contains(tc.Markdown, want.Raw) {
						t.Fatalf("fixture is missing expected source %q", want.Raw)
					}
					switch want.Kind {
					case "type_meta", "prop", "process_meta", "process_bind":
						if want.Reference == nil || want.Reference.TargetID == "" {
							t.Fatalf("fixture is missing a target for %q", want.Raw)
						}
						if (want.Kind == "prop" && want.Reference.Name == "") || (want.Kind == "process_bind" && want.Reference.Version == 0) {
							t.Fatalf("fixture is missing a name or version for %q", want.Raw)
						}
					}
				}
				parsed, diags := collab.ParseWikiMarkdown(tc.Markdown, nil)
				backfilled, err := collab.BackfillWikiMarkdown(tc.Markdown, parsed)
				var graph, repeat collab.StateMachineIR
				if tc.StateMachine != nil {
					graph = collab.AnalyzeWikiMarkdown(tc.Markdown, collab.PokaYokeOptions{}).StateMachine
					repeat = collab.AnalyzeWikiMarkdown(backfilled, collab.PokaYokeOptions{}).StateMachine
				}
				t.Logf("trigger returned %d primitives and %d diagnostics, backfill error %v, graph nodes %d/%d", len(parsed), len(diags), err, len(graph.Nodes), len(repeat.Nodes))
				if len(diags) != 0 || len(parsed) != len(tc.Primitives) {
					t.Fatalf("parse = %d primitives, diagnostics %v; want %d primitives and no diagnostics", len(parsed), diags, len(tc.Primitives))
				}
				for i, got := range parsed {
					want := tc.Primitives[i]
					start := strings.Index(tc.Markdown, want.Raw)
					if got.Kind != want.Kind || got.Text != want.Text || got.Start != start || got.End != start+len(want.Raw) {
						t.Errorf("primitive %d = %+v; want %s %q at bytes [%d,%d)", i, got, want.Kind, want.Text, start, start+len(want.Raw))
					}
					if want.Reference != nil {
						if ref, ok := got.StructuralReference(); !ok || ref != *want.Reference {
							t.Errorf("%s payload = %+v (present=%t); want %+v", want.Kind, ref, ok, *want.Reference)
						}
					}
				}
				if err != nil || backfilled != tc.Markdown {
					t.Fatalf("backfill changed the original bytes: %q, err = %v", backfilled, err)
				}
				if tc.StateMachine != nil {
					if !reflect.DeepEqual(graph, repeat) {
						t.Fatalf("state machine changed after backfill: %+v vs %+v", graph, repeat)
					}
					assertStage7Graph(t, graph, *tc.StateMachine)
				}
			})
		}
	})
}

func assertStage7FixtureHeading(t *testing.T, markdown string) {
	t.Helper()
	headings := collab.ExtractHeadings(markdown)
	if len(headings) != 1 || headings[0].Level != 1 || headings[0].Text == "" {
		t.Fatalf("want a valid Markdown fixture heading, got %+v", headings)
	}
}

func assertStage7Graph(t *testing.T, got, want collab.StateMachineIR) {
	t.Helper()
	sortGraph := func(graph collab.StateMachineIR) collab.StateMachineIR {
		graph.Nodes = slices.SortedFunc(slices.Values(graph.Nodes), func(a, b collab.StateMachineNode) int { return strings.Compare(a.ID, b.ID) })
		graph.Edges = slices.SortedFunc(slices.Values(graph.Edges), func(a, b collab.StateMachineEdge) int { return strings.Compare(a.ID, b.ID) })
		graph.Roles = slices.SortedFunc(slices.Values(graph.Roles), func(a, b collab.StateMachineRole) int { return strings.Compare(a.Name, b.Name) })
		return graph
	}
	if !reflect.DeepEqual(sortGraph(got), sortGraph(want)) {
		t.Fatalf("state machine = %+v, want %+v", got, want)
	}
}

func TestPokaYoke_FourAxes(t *testing.T) {
	t.Parallel()
	corpus := loadStage7Corpus(t)
	for _, tc := range corpus.Diagnostics {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			assertStage7FixtureHeading(t, tc.Markdown)
			assertStage7FixtureDiagnostics(t, tc)
			got := collab.AnalyzeWikiMarkdown(tc.Markdown, collab.PokaYokeOptions{
				ResolveGuard: func(predicate string) (collab.GuardConstraint, bool) {
					guard, ok := tc.Guards[predicate]
					return guard, ok
				},
			})
			var control collab.PokaYokeResult
			if tc.ControlMarkdown != "" {
				assertStage7FixtureHeading(t, tc.ControlMarkdown)
				const reopen = "[[transition:reopen(signed->pending)@on:type:Contract|reopen]]" + "\n"
				if tc.Markdown != tc.ControlMarkdown+reopen {
					t.Fatal("terminal outedge case must add only the reopen edge to its control")
				}
				control = collab.AnalyzeWikiMarkdown(tc.ControlMarkdown, collab.PokaYokeOptions{})
				t.Logf("control returned publishable=%t with %d diagnostics", control.Publishable, len(control.Diagnostics))
			}
			t.Logf("trigger returned publishable=%t with %d diagnostics", got.Publishable, len(got.Diagnostics))
			assertStage7Diagnostics(t, got, tc)
			if tc.ControlMarkdown != "" {
				if !control.Publishable || len(control.Diagnostics) != 0 {
					t.Fatalf("control should publish without diagnostics: %+v", control)
				}
				if len(got.Diagnostics) != len(tc.Diagnostics) {
					t.Errorf("the added terminal outedge should be the only finding: %+v", got.Diagnostics)
				}
			}
			if tc.StateMachine != nil {
				assertStage7Graph(t, got.StateMachine, *tc.StateMachine)
			}
		})
	}
}

func assertStage7FixtureDiagnostics(t *testing.T, tc stage7DiagnosticVector) {
	t.Helper()
	lines := strings.Split(tc.Markdown, "\n")
	for _, want := range tc.Diagnostics {
		at := want.Position
		if want.Axis == 1 {
			if at.UTF16Offset == nil {
				t.Fatalf("Axis 1 golden diagnostic %s is missing utf16_offset", want.Code)
			}
			prefix := stage7DiagnosticPrefix(t, tc.Markdown, at.Line, at.Col)
			if offset := len(utf16.Encode([]rune(prefix))); offset != *at.UTF16Offset {
				t.Fatalf("golden UTF-16 offset for %s at %d:%d = %d, want %d from original Markdown", want.Code, at.Line, at.Col, *at.UTF16Offset, offset)
			}
		} else if at.Line > 0 && (at.Line > len(lines) || !strings.Contains(lines[at.Line-1], "[[")) {
			t.Fatalf("golden diagnostic %s points outside a primitive line: %+v", want.Code, at)
		}
	}
	for predicate := range tc.Guards {
		if !strings.Contains(tc.Markdown, "#guard:"+predicate+"|") {
			t.Fatalf("guard fixture %q is unreferenced", predicate)
		}
	}
}

// Recover the source prefix from the one-based line and code point column.
// Keeping the original line terminators makes CRLF count as two UTF-16 units.
func stage7DiagnosticPrefix(t *testing.T, markdown string, line, col int) string {
	t.Helper()
	lines := strings.SplitAfter(markdown, "\n")
	if line < 1 || line > len(lines) || col < 1 {
		t.Fatalf("invalid diagnostic location %d:%d", line, col)
	}
	row := []rune(lines[line-1])
	if col > len(row) || !strings.HasPrefix(string(row[col-1:]), "[[") {
		t.Fatalf("diagnostic location %d:%d does not start at a primitive", line, col)
	}
	return strings.Join(lines[:line-1], "") + string(row[:col-1])
}

func assertStage7Diagnostics(t *testing.T, got collab.PokaYokeResult, tc stage7DiagnosticVector) {
	t.Helper()
	if got.Publishable != tc.Publishable {
		t.Errorf("publishable = %t; want %t; diagnostics: %+v", got.Publishable, tc.Publishable, got.Diagnostics)
	}
	if len(tc.Diagnostics) == 0 && len(got.Diagnostics) != 0 {
		t.Errorf("expected all axes clean, got %+v", got.Diagnostics)
	}
	for _, diag := range got.Diagnostics {
		if tc.Publishable && diag.Severity == "error" {
			t.Errorf("publishable fixture contains a blocking diagnostic: %+v", diag)
		}
		if tc.Name == "external_mangle_guard_requires_runtime_disambiguation" && diag.Axis == 4 && diag.Code != "REQUIRES_RUNTIME_DISAMBIGUATION" {
			t.Errorf("unresolved external predicate received a static conclusion: %+v", diag)
		}
	}
	remaining := slices.Clone(got.Diagnostics)
	for _, want := range tc.Diagnostics {
		i := slices.IndexFunc(remaining, func(diag collab.PokaYokeDiagnostic) bool { return stage7DiagnosticMatches(diag, want) })
		if i < 0 {
			t.Errorf("missing diagnostic %+v; remaining findings: %+v", want, remaining)
		} else {
			remaining = slices.Delete(remaining, i, i+1)
		}
	}
	ghosts := make([]string, 0, len(tc.GhostNodes))
	for _, node := range got.StateMachine.Nodes {
		if node.Ghost {
			ghosts = append(ghosts, node.ID)
		}
	}
	if !slices.Equal(slices.Sorted(slices.Values(ghosts)), slices.Sorted(slices.Values(tc.GhostNodes))) {
		t.Errorf("ghost nodes = %v, want %v", ghosts, tc.GhostNodes)
	}
}

func stage7DiagnosticMatches(got collab.PokaYokeDiagnostic, want stage7ExpectedDiagnostic) bool {
	if got.Axis != want.Axis || got.Code != want.Code || got.Severity != want.Severity || got.Counterexample != want.Counterexample || got.Message == "" {
		return false
	}
	if (want.Position.Line > 0 && got.Position.Line != want.Position.Line) || (want.Position.Col > 0 && got.Position.Col != want.Position.Col) {
		return false
	}
	offset := want.Position.UTF16Offset
	if (want.Axis == 1 && offset == nil) || (offset != nil && got.Position.UTF16Offset != *offset) {
		return false
	}
	if len(want.Related) != len(got.Related) && len(want.Related) > 0 {
		return false
	}
	for i, at := range want.Related {
		if got.Related[i].Line != at.Line || got.Related[i].Col != at.Col {
			return false
		}
	}
	return true
}

func TestPokaYoke_SyntaxOffsetOracle(t *testing.T) {
	t.Parallel()
	cases := 0
	for _, tc := range loadStage7Corpus(t).Diagnostics {
		if tc.Name != "closed_syntax_after_valid_primitive_and_emoji" && tc.Name != "closed_syntax_at_zero_offset" {
			continue
		}
		cases++
		t.Run(tc.Name, func(t *testing.T) {
			assertStage7FixtureDiagnostics(t, tc)
			if len(tc.Diagnostics) != 1 || tc.Diagnostics[0].Axis != 1 {
				t.Fatal("expected a single syntax finding")
			}
			want := tc.Diagnostics[0]
			offset := *want.Position.UTF16Offset
			got := collab.PokaYokeDiagnostic{
				Axis: want.Axis, Code: want.Code, Severity: want.Severity, Message: "invalid syntax",
				Position: collab.SourcePosition{Line: want.Position.Line, Col: want.Position.Col, UTF16Offset: offset},
			}
			if !stage7DiagnosticMatches(got, want) {
				t.Fatal("matcher rejected the exact UTF-16 position")
			}
			omitted := want
			omitted.Position.UTF16Offset = nil
			if stage7DiagnosticMatches(got, omitted) {
				t.Fatal("matcher accepted an omitted UTF-16 expectation")
			}
			if tc.Name == "closed_syntax_at_zero_offset" {
				got.Position.UTF16Offset = 1
				if offset != 0 || stage7DiagnosticMatches(got, want) {
					t.Fatal("matcher must require exact offset zero at the start of the document")
				}
				return
			}
			prefix := stage7DiagnosticPrefix(t, tc.Markdown, want.Position.Line, want.Position.Col)
			for _, wrong := range []int{0, len(prefix), len([]rune(prefix))} {
				got.Position.UTF16Offset = wrong
				if wrong == offset || stage7DiagnosticMatches(got, want) {
					t.Errorf("offset %d must not match UTF-16 offset %d", wrong, offset)
				}
			}
		})
	}
	if cases != 2 {
		t.Fatalf("want both syntax offset oracle fixtures, got %d", cases)
	}
}

func TestPokaYoke_Adversarial(t *testing.T) {
	// Probe 1 (Sibling Entrypoints): code_fence_isolation interleaves parser, backfill and analyzer; no background state.
	// Probe 2 (Key/Quota Collision): same_name_across_kinds exercises role, state and transition keys; no quota.
	// Probe 3 (Independent Oracles): ce09_order_and_language_invariance includes a semantic-change control; no persistence.
	// Probe 4 (Fault-Rollback Purity): redaction_side_channel and process_reference_redaction_parity switch caller views; no writes.
	// Probe 5 (Zero-Bypass External Seam): code_fence_isolation and the redaction cases cross raw Markdown and JSON.
	t.Parallel()
	corpus := loadStage7Corpus(t)

	t.Run("code_fence_isolation", func(t *testing.T) {
		t.Parallel()
		if len(corpus.Adversarial.Fences) != 2 {
			t.Fatal("want both ordinary fence languages")
		}
		for _, tc := range corpus.Adversarial.Fences {
			t.Run(tc.Language, func(t *testing.T) {
				t.Parallel()
				// The existing parser must ignore the legacy entity and unrecognized tokens in the fence.
				control, diagnostics := collab.ParseWikiMarkdown(tc.Markdown, nil)
				if len(diagnostics) != 0 || len(control) != 1 || control[0].EntityID != "person:public" {
					t.Fatalf("broken fence fixture: primitives = %+v, diagnostics = %+v", control, diagnostics)
				}
				base := corpus.Parsing[1].Markdown
				combined := base + "\n" + tc.Markdown
				parsed, diags := collab.ParseWikiMarkdown(combined, nil)
				baseline := collab.AnalyzeWikiMarkdown(base, collab.PokaYokeOptions{})
				withFence := collab.AnalyzeWikiMarkdown(combined, collab.PokaYokeOptions{})
				backfilled, err := collab.BackfillWikiMarkdown(combined, parsed)
				t.Logf("trigger returned %d parse diagnostics, graph edges %d/%d, and backfill %d bytes (error %v)", len(diags), len(baseline.StateMachine.Edges), len(withFence.StateMachine.Edges), len(backfilled), err)
				if len(diags) != 0 || len(parsed) != len(corpus.Parsing[1].Primitives)+1 {
					t.Fatalf("combined fixture parsed %d primitives with diagnostics %+v", len(parsed), diags)
				}
				if err != nil || backfilled != combined {
					t.Fatalf("backfill did not preserve the display example: %q, %v", backfilled, err)
				}
				if !withFence.Publishable || len(withFence.Diagnostics) != 0 || !reflect.DeepEqual(withFence.StateMachine, baseline.StateMachine) {
					t.Fatalf("fenced declaration changed analysis: got %+v, baseline %+v", withFence, baseline)
				}
				graph := stage7JSON(t, withFence.StateMachine)
				if strings.Contains(graph, tc.FencedTransitionID) || strings.Contains(graph, tc.FencedStateID) {
					t.Fatalf("fenced identifiers reached graph output: %s", graph)
				}
			})
		}
	})

	t.Run("same_name_across_kinds", func(t *testing.T) {
		t.Parallel()
		tc := corpus.Adversarial.SameName
		assertStage7FixtureHeading(t, tc.Markdown)
		for _, prefix := range []string{"[[role:", "[[state:", "[[transition:"} {
			if tc.Name == "" || !strings.Contains(tc.Markdown, prefix+tc.Name) {
				t.Fatalf("fixture does not share name %q across kinds", tc.Name)
			}
		}
		result := collab.AnalyzeWikiMarkdown(tc.Markdown, collab.PokaYokeOptions{})
		t.Logf("trigger returned %d roles, %d states, %d edges", len(result.StateMachine.Roles), len(result.StateMachine.Nodes), len(result.StateMachine.Edges))
		if !result.Publishable || len(result.Diagnostics) != 0 {
			t.Fatalf("same name in three kinds was rejected: %+v", result)
		}
		assertStage7Graph(t, result.StateMachine, collab.StateMachineIR{
			ProcessDefID: "process_def:leasing",
			Nodes:        []collab.StateMachineNode{{ID: tc.Name, Initial: true}, {ID: "end", Terminal: true}},
			Edges:        []collab.StateMachineEdge{{ID: tc.Name, From: tc.Name, To: "end", EventTypeID: "type:Contract", MatchRoles: []string{tc.Name}}},
			Roles:        []collab.StateMachineRole{{Name: tc.Name, TypeID: "type:Person"}},
		})
	})

	t.Run("ce09_order_and_language_invariance", func(t *testing.T) {
		t.Parallel()
		tc := corpus.Adversarial.CE09
		for _, markdown := range []string{tc.Base, tc.Reordered, tc.SemanticChange} {
			assertStage7FixtureHeading(t, markdown)
		}
		headings := collab.ExtractHeadings(tc.Reordered)
		if headings[0].Text != "店舗賃貸の契約手続き" || !strings.Contains(tc.Base, "[[entity:person:public|") || strings.Contains(tc.Reordered, "[[entity:") {
			t.Fatal("CE-09 fixture did not translate the title and remove the entity mention")
		}
		if strings.Index(tc.Base, "[[state:pending") >= strings.Index(tc.Base, "[[transition:view") ||
			strings.Index(tc.Reordered, "[[state:pending") <= strings.Index(tc.Reordered, "[[transition:view") {
			t.Fatal("CE-09 fixture did not reorder primitive paragraphs")
		}
		if tc.SemanticChange != strings.Replace(tc.Reordered, "#guard:eligible_viewing", "#guard:other_viewing", 1) || tc.SemanticChange == tc.Reordered {
			t.Fatal("CE-09 semantic control did not change just the guard")
		}
		base := collab.AnalyzeWikiMarkdown(tc.Base, collab.PokaYokeOptions{})
		reordered := collab.AnalyzeWikiMarkdown(tc.Reordered, collab.PokaYokeOptions{})
		changed := collab.AnalyzeWikiMarkdown(tc.SemanticChange, collab.PokaYokeOptions{})
		t.Logf("trigger returned digests %q / %q / %q", base.SemanticDigest, reordered.SemanticDigest, changed.SemanticDigest)
		if !base.Publishable || !reordered.Publishable || !changed.Publishable {
			t.Fatalf("CE-09 compared an invalid definition: base=%+v reordered=%+v changed=%+v", base.Diagnostics, reordered.Diagnostics, changed.Diagnostics)
		}
		if base.SemanticDigest == "" || base.SemanticDigest != reordered.SemanticDigest || changed.SemanticDigest == "" || changed.SemanticDigest == base.SemanticDigest {
			t.Fatalf("CE-09 digests: base = %q, reordered = %q, changed guard = %q", base.SemanticDigest, reordered.SemanticDigest, changed.SemanticDigest)
		}
		if base.StateMachine.ProcessDefID != "process_def:leasing" || reordered.StateMachine.ProcessDefID != base.StateMachine.ProcessDefID {
			t.Fatalf("CE-09 definition identity changed: %q / %q", base.StateMachine.ProcessDefID, reordered.StateMachine.ProcessDefID)
		}
	})

	t.Run("redaction_side_channel", func(t *testing.T) {
		t.Parallel()
		tc := corpus.Adversarial.Redaction
		assertStage7FixtureHeading(t, tc.Markdown)
		if len(tc.DeniedRules) != 1 || len(tc.DeniedEntityIDs) == 0 || len(tc.BodyCases) != 4 {
			t.Fatal("redaction fixture is missing a reference group")
		}
		for _, needle := range slices.Concat(tc.DeniedEntityIDs, tc.DeniedRules) {
			if needle == "" || !strings.Contains(tc.Markdown, needle) {
				t.Fatalf("redaction canary %q is absent from source", needle)
			}
		}
		full := collab.RedactionContext{EntityID: "process_def:leasing", Policy: stage7Policy{}}
		restricted := collab.RedactionContext{EntityID: full.EntityID, Policy: stage7Policy{entities: tc.DeniedEntityIDs, rules: tc.DeniedRules}}
		unrestrictedBody, changedFull := collab.RedactWikiMarkdown(tc.Markdown, full)
		restrictedBody, changedRestricted := collab.RedactWikiMarkdown(tc.Markdown, restricted)
		if !changedRestricted || strings.Contains(restrictedBody, "person:secret_legacy_canary") || !strings.Contains(restrictedBody, "person:public") {
			t.Fatal("existing entity redaction did not exercise both policy branches")
		}
		first := collab.AnalyzeWikiMarkdown(tc.Markdown, collab.PokaYokeOptions{Redaction: &full})
		denied := collab.AnalyzeWikiMarkdown(tc.Markdown, collab.PokaYokeOptions{Redaction: &restricted})
		guardOnly := collab.RedactionContext{EntityID: full.EntityID, Policy: stage7Policy{rules: tc.DeniedRules}}
		guardOnlyBody, _ := collab.RedactWikiMarkdown(tc.Markdown, guardOnly)
		guardOnlyResult := collab.AnalyzeWikiMarkdown(tc.Markdown, collab.PokaYokeOptions{Redaction: &guardOnly})
		again := collab.AnalyzeWikiMarkdown(tc.Markdown, collab.PokaYokeOptions{Redaction: &full})
		typeRefBodies := make([]string, len(tc.BodyCases))
		for i, body := range tc.BodyCases {
			if !strings.Contains(body.Markdown, body.Denied) || body.Denied == "" {
				t.Fatal("structural redaction fixture lacks its canary")
			}
			ctx := collab.RedactionContext{EntityID: full.EntityID, Policy: stage7Policy{entities: []string{body.Denied}}}
			typeRefBodies[i], _ = collab.RedactWikiMarkdown(body.Markdown, ctx)
		}
		t.Logf("policy views returned %d/%d/%d/%d diagnostics and changed %t (%d Markdown bytes) for the unrestricted view, %d bytes for the rule-only view", len(first.Diagnostics), len(denied.Diagnostics), len(guardOnlyResult.Diagnostics), len(again.Diagnostics), changedFull, len(unrestrictedBody), len(guardOnlyBody))
		if changedFull || unrestrictedBody != tc.Markdown {
			t.Fatal("unrestricted caller did not retain the original Markdown")
		}
		if first.Publishable || denied.Publishable || len(first.Diagnostics) == 0 || !reflect.DeepEqual(first, again) {
			t.Fatalf("restricted view lost the blocking finding or contaminated the next unrestricted result: %+v / %+v / %+v", first, denied, again)
		}
		fullDiagnostics := stage7JSON(t, first.Diagnostics)
		if !strings.Contains(fullDiagnostics, "GUARD_CONFLICT") || !strings.Contains(fullDiagnostics, tc.DeniedRules[0]) {
			t.Fatalf("unrestricted diagnostic did not exercise a real guard conflict with the protected predicate: %s", fullDiagnostics)
		}
		fullGraph := stage7JSON(t, first.StateMachine)
		if !strings.Contains(fullGraph, "type:private_reviewer_canary") || !strings.Contains(fullGraph, "type:private_event_canary") || !strings.Contains(fullGraph, tc.DeniedRules[0]) {
			t.Fatalf("unrestricted graph lacks protected references: %s", fullGraph)
		}
		deniedDiagnostics := stage7JSON(t, denied.Diagnostics)
		deniedGraph := stage7JSON(t, denied.StateMachine)
		for _, surface := range []struct{ name, output string }{
			{"Markdown body", restrictedBody}, {"diagnostic JSON", deniedDiagnostics}, {"graph JSON", deniedGraph},
		} {
			assertStage7Redacted(t, surface.name, surface.output, slices.Concat(tc.DeniedEntityIDs, tc.DeniedRules))
		}
		guardOnlyGraph := stage7JSON(t, guardOnlyResult.StateMachine)
		assertStage7Redacted(t, "rule-only Markdown view", guardOnlyBody, tc.DeniedRules)
		assertStage7Redacted(t, "rule-only diagnostics view", stage7JSON(t, guardOnlyResult.Diagnostics), tc.DeniedRules)
		assertStage7Redacted(t, "rule-only graph view", guardOnlyGraph, tc.DeniedRules)
		if guardOnlyResult.Publishable || !strings.Contains(guardOnlyGraph, "type:private_event_canary") {
			t.Fatal("denying only the predicate removed a visible event or the blocking verdict")
		}
		for i, body := range tc.BodyCases {
			assertStage7Redacted(t, body.Name, typeRefBodies[i], []string{body.Denied})
		}
		if !strings.Contains(deniedDiagnostics, "GUARD_CONFLICT") || !strings.Contains(restrictedBody, "```hcl") ||
			!strings.Contains(deniedGraph, "type:PublicEvent") || !strings.Contains(deniedGraph, "public_rule") ||
			!strings.Contains(restrictedBody, "type:PublicEvent") || !strings.Contains(restrictedBody, "public_rule") {
			t.Fatal("redaction discarded useful public context or the conflict itself")
		}
	})

	t.Run("process_reference_redaction_parity", func(t *testing.T) {
		t.Parallel()
		tc := corpus.Adversarial.Redaction.ProcessReference
		assertStage7FixtureHeading(t, tc.Markdown)
		slot := "[[process_meta:" + tc.ProcessDefID + "|"
		if tc.DocumentID == "" || tc.ProcessDefID == "" || tc.DocumentID == tc.ProcessDefID ||
			strings.Count(tc.Markdown, tc.ProcessDefID) != 1 || !strings.Contains(tc.Markdown, slot) {
			t.Fatal("fixture must reference a separate process definition in its metadata")
		}
		publicTransition := "[[transition:" + tc.PublicEdge.ID + "(" + tc.PublicEdge.From + "->" + tc.PublicEdge.To + ")@on:" + tc.PublicEdge.EventTypeID + "|"
		if !strings.Contains(tc.Markdown, publicTransition) {
			t.Fatal("fixture does not contain the expected public transition")
		}
		allow := collab.RedactionContext{EntityID: tc.DocumentID, Policy: stage7Policy{}}
		deny := collab.RedactionContext{EntityID: tc.DocumentID, Policy: stage7Policy{entities: []string{tc.ProcessDefID}}}
		allowedBody, changedAllowed := collab.RedactWikiMarkdown(tc.Markdown, allow)
		deniedBody, changedDenied := collab.RedactWikiMarkdown(tc.Markdown, deny)
		allowed := collab.AnalyzeWikiMarkdown(tc.Markdown, collab.PokaYokeOptions{Redaction: &allow})
		denied := collab.AnalyzeWikiMarkdown(tc.Markdown, collab.PokaYokeOptions{Redaction: &deny})
		t.Logf("views returned %d/%d edges and %d/%d body bytes (changed %t/%t)", len(allowed.StateMachine.Edges), len(denied.StateMachine.Edges), len(allowedBody), len(deniedBody), changedAllowed, changedDenied)
		if changedAllowed || allowedBody != tc.Markdown || allowed.StateMachine.ProcessDefID != tc.ProcessDefID {
			t.Fatalf("allow view must preserve the body and process definition ID: body=%q IR=%+v", allowedBody, allowed.StateMachine)
		}
		wantBody := strings.Replace(tc.Markdown, slot, "[[process_meta:[REDACTED]|", 1)
		if !changedDenied || deniedBody != wantBody || denied.StateMachine.ProcessDefID != "[REDACTED]" {
			t.Fatalf("deny view must replace the process reference in its body slot and graph field: body=%q IR=%+v", deniedBody, denied.StateMachine)
		}
		if !allowed.Publishable || len(allowed.Diagnostics) != 0 || denied.Publishable != allowed.Publishable || len(denied.Diagnostics) != 0 {
			t.Fatalf("both views must publish without findings: allow=%+v deny=%+v", allowed, denied)
		}
		if len(allowed.StateMachine.Edges) != 1 || !reflect.DeepEqual(allowed.StateMachine.Edges[0], tc.PublicEdge) {
			t.Fatalf("allow view did not project the public transition: %+v", allowed.StateMachine.Edges)
		}
		wantGraph := allowed.StateMachine
		wantGraph.ProcessDefID = "[REDACTED]"
		assertStage7Graph(t, denied.StateMachine, wantGraph)
		assertStage7Redacted(t, "process graph JSON", stage7JSON(t, denied.StateMachine), []string{tc.ProcessDefID})
	})

	t.Run("rule_visibility_defaults_to_deny", func(t *testing.T) {
		t.Parallel()
		tc := corpus.Adversarial.Redaction
		assertStage7FixtureHeading(t, tc.Markdown)
		predicates := []string{"private_rule_canary", "public_rule"}
		for _, predicate := range predicates {
			if !strings.Contains(tc.Markdown, "#guard:"+predicate+"|") {
				t.Fatalf("fixture is missing guard %q", predicate)
			}
		}
		full := collab.RedactionContext{EntityID: "process_def:leasing", Policy: stage7Policy{}}
		// Expose only the legacy method set; this caller cannot authorize rule reads.
		legacy := collab.RedactionContext{EntityID: full.EntityID, Policy: struct{ collab.RedactionPolicy }{full.Policy}}
		body, changed := collab.RedactWikiMarkdown(tc.Markdown, legacy)
		allowed := collab.AnalyzeWikiMarkdown(tc.Markdown, collab.PokaYokeOptions{Redaction: &full})
		denied := collab.AnalyzeWikiMarkdown(tc.Markdown, collab.PokaYokeOptions{Redaction: &legacy})
		t.Logf("legacy policy returned %d body bytes (changed %t) and %d edges (allow view %d)", len(body), changed, len(denied.StateMachine.Edges), len(allowed.StateMachine.Edges))
		wantBody := tc.Markdown
		for _, predicate := range predicates {
			wantBody = strings.ReplaceAll(wantBody, "#guard:"+predicate+"|", "#guard:[REDACTED]|")
		}
		if !changed || body != wantBody {
			t.Fatalf("legacy policy must redact only guard slots: %q", body)
		}
		wantGraph := allowed.StateMachine
		wantGraph.Edges = slices.Clone(wantGraph.Edges)
		seen := map[string]bool{}
		for i, edge := range wantGraph.Edges {
			if slices.Contains(predicates, edge.Guard) {
				seen[edge.Guard] = true
				wantGraph.Edges[i].Guard = "[REDACTED]"
			}
		}
		if len(seen) != len(predicates) || allowed.Publishable || denied.Publishable || len(allowed.Diagnostics) != len(denied.Diagnostics) {
			t.Fatalf("legacy policy changed validation or the control lacks visible guards: allow=%+v deny=%+v", allowed, denied)
		}
		assertStage7Graph(t, denied.StateMachine, wantGraph)
		assertStage7Redacted(t, "legacy policy diagnostics", stage7JSON(t, denied.Diagnostics), predicates)
	})
}

type stage7Policy struct {
	entities []string
	rules    []string
}

var _ collab.RuleRedactionPolicy = stage7Policy{}

func (p stage7Policy) CanReadEntity(id string) bool      { return !slices.Contains(p.entities, id) }
func (p stage7Policy) CanReadRule(predicate string) bool { return !slices.Contains(p.rules, predicate) }
func (stage7Policy) CanReadObservation(string) bool      { return true }
func (stage7Policy) CanSeeActiveLink(string) bool        { return true }

func stage7JSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode caller-visible bytes: %v", err)
	}
	return string(raw)
}

func assertStage7Redacted(t *testing.T, surface, output string, denied []string) {
	t.Helper()
	if !strings.Contains(output, "[REDACTED]") {
		t.Errorf("%s lacks [REDACTED]: %s", surface, output)
	}
	for _, id := range denied {
		if strings.Contains(output, id) {
			t.Errorf("%s leaked denied reference %q: %s", surface, id, output)
		}
	}
}

func TestPokaYoke_QC059_FenceTabContainer(t *testing.T) {
	t.Parallel()
	md := "- Example\n\n\t~~~hcl\n\t[[state:example*initial|Example]]\n\t~~~\n\n[[entity:person:public|Visible]]\n"
	parsed, diags := collab.ParseWikiMarkdown(md, nil)
	if len(diags) != 0 || len(parsed) != 1 || parsed[0].EntityID != "person:public" {
		t.Fatalf("tab-indented list fence leaked into parse: primitives=%+v diagnostics=%+v", parsed, diags)
	}
	result := collab.AnalyzeWikiMarkdown(md, collab.PokaYokeOptions{})
	if len(result.StateMachine.Nodes) != 0 || len(result.StateMachine.Edges) != 0 || len(result.Diagnostics) != 0 {
		t.Fatalf("tab-indented list fence leaked into analysis: %+v / %+v", result.StateMachine, result.Diagnostics)
	}
	backfilled, err := collab.BackfillWikiMarkdown(md, parsed)
	if err != nil || backfilled != md {
		t.Fatalf("backfill changed bytes: err=%v backfilled=%q", err, backfilled)
	}
}

func TestPokaYoke_QC059_GrammarRequiredSlots(t *testing.T) {
	t.Parallel()
	invalid := []string{
		"[[role:customer->type:Person]]",
		"[[state:pending*initial]]",
		"[[transition:next(a->b)@on:type:Contract]]",
		"[[transition:next(a->b)@on:type:Contract#match:customer,customer|Next]]",
		"[[transition:next(a->b)@on:type:Contract#match:customer,customer#guard:eligible|Next]]",
	}
	for _, md := range invalid {
		t.Run("invalid/"+md, func(t *testing.T) {
			parsed, diags := collab.ParseWikiMarkdown(md, nil)
			if len(parsed) != 0 || len(diags) != 1 || diags[0].Code != "INVALID_WIKI_SYNTAX" ||
				diags[0].Line < 1 || diags[0].Col < 1 || diags[0].Message == "" {
				t.Fatalf("invalid slot accepted: primitives=%+v diagnostics=%+v", parsed, diags)
			}
		})
	}
	valid := []string{
		"[[role:customer->type:Person|Customer]]",
		"[[state:pending*initial|Pending]]",
		"[[transition:next(a->b)@on:type:Contract|Next]]",
		"[[transition:next(a->b)@on:type:Contract#match:customer,property|Next]]",
		"[[transition:next(a->b)@on:type:Contract#match:customer#guard:eligible|Next]]",
	}
	for _, md := range valid {
		t.Run("valid/"+md, func(t *testing.T) {
			parsed, diags := collab.ParseWikiMarkdown(md, nil)
			if len(parsed) != 1 || len(diags) != 0 {
				t.Fatalf("valid capsule rejected: primitives=%+v diagnostics=%+v", parsed, diags)
			}
		})
	}
}

func TestPokaYoke_QC059_GhostPathReachability(t *testing.T) {
	t.Parallel()
	base := `[[state:a*initial|A]] [[state:c*terminal|C]]
[[transition:start(a->missing)@on:type:Started|Start]]
[[transition:end(missing->c)@on:type:Completed|End]]`
	result := collab.AnalyzeWikiMarkdown(base, collab.PokaYokeOptions{})
	undefined, unreachable := 0, 0
	for _, d := range result.Diagnostics {
		switch d.Code {
		case "UNDEFINED_STATE":
			undefined++
		case "UNREACHABLE_STATE":
			unreachable++
		}
	}
	if undefined != 2 || unreachable != 1 {
		t.Fatalf("ghost bridge diagnostics: undefined=%d unreachable=%d all=%+v", undefined, unreachable, result.Diagnostics)
	}
	ghostFound := false
	for _, node := range result.StateMachine.Nodes {
		if node.ID == "missing" && node.Ghost {
			ghostFound = true
		}
	}
	if !ghostFound || len(result.StateMachine.Edges) != 2 {
		t.Fatalf("ghost IR not retained: %+v", result.StateMachine)
	}
	withDirect := base + "\n[[transition:direct(a->c)@on:type:Direct|Direct]]"
	cleared := collab.AnalyzeWikiMarkdown(withDirect, collab.PokaYokeOptions{})
	for _, d := range cleared.Diagnostics {
		if d.Code == "UNREACHABLE_STATE" {
			t.Fatalf("declared a->c did not clear unreachable: %+v", cleared.Diagnostics)
		}
	}
}

func TestPokaYoke_QC059_MissingInitialPosition(t *testing.T) {
	t.Parallel()
	md := "# Draft\r\n\r\n🚩 [[state:pending|Pending]]"
	result := collab.AnalyzeWikiMarkdown(md, collab.PokaYokeOptions{})
	want := collab.SourcePosition{Line: 3, Col: 3, UTF16Offset: 14}
	for _, d := range result.Diagnostics {
		if d.Code != "MISSING_INITIAL" {
			continue
		}
		if result.Publishable || d.Position != want {
			t.Fatalf("MISSING_INITIAL position=%+v publishable=%t, want %+v", d.Position, result.Publishable, want)
		}
		return
	}
	t.Fatalf("missing MISSING_INITIAL diagnostic: %+v", result.Diagnostics)
}

func TestPokaYoke_QC059_ExternalGuardDefaultCompetition(t *testing.T) {
	t.Parallel()
	md := `[[state:a*initial|A]] [[state:b*terminal|B]] [[state:c*terminal|C]]
[[transition:standard(a->b)@on:type:Review|Standard]]
[[transition:special(a->c)@on:type:Review#guard:external_review|Special]]`
	result := collab.AnalyzeWikiMarkdown(md, collab.PokaYokeOptions{})
	if !result.Publishable || len(result.Diagnostics) != 1 || result.Diagnostics[0].Code != "REQUIRES_RUNTIME_DISAMBIGUATION" || result.Diagnostics[0].Severity != "warning" {
		t.Fatalf("unresolved mixed competition: %+v", result)
	}
	resolved := collab.AnalyzeWikiMarkdown(md, collab.PokaYokeOptions{ResolveGuard: func(string) (collab.GuardConstraint, bool) {
		return collab.GuardConstraint{Field: "rate", Operator: ">", Operand: "0"}, true
	}})
	if resolved.Publishable || len(resolved.Diagnostics) != 1 || resolved.Diagnostics[0].Code != "GUARD_CONFLICT" {
		t.Fatalf("resolved mixed competition: %+v", resolved)
	}
}

func TestPokaYoke_QC059_SameTargetUnconditionalCompetition(t *testing.T) {
	t.Parallel()
	md := `[[state:a*initial|A]] [[state:b*terminal|B]]
[[transition:done(a->b)@on:type:Completed|Done]]
[[transition:finish(a->b)@on:type:Completed|Finish]]`
	result := collab.AnalyzeWikiMarkdown(md, collab.PokaYokeOptions{})
	if result.Publishable || len(result.Diagnostics) != 1 || result.Diagnostics[0].Code != "GUARD_CONFLICT" {
		t.Fatalf("same-target unconditional competition: %+v", result)
	}
	msg := result.Diagnostics[0].Message
	if !strings.Contains(msg, "same state") || strings.Contains(msg, "different states") || !strings.Contains(msg, "done") || !strings.Contains(msg, "finish") {
		t.Fatalf("diagnostic text did not describe both endpoints: %q", msg)
	}
	control := `[[state:a*initial|A]] [[state:b*terminal|B]]
[[transition:done(a->b)@on:type:Completed|Done]]
[[transition:finish(a->b)@on:type:Other|Finish]]`
	if got := collab.AnalyzeWikiMarkdown(control, collab.PokaYokeOptions{}); !got.Publishable || len(got.Diagnostics) != 0 {
		t.Fatalf("distinct events should not compete: %+v", got)
	}
}

func TestPokaYoke_QC059_GuardEnumSingleton(t *testing.T) {
	t.Parallel()
	md := `[[state:a*initial|A]] [[state:b*terminal|B]] [[state:c*terminal|C]]
[[transition:first(a->b)@on:type:Review#guard:lower|First]]
[[transition:second(a->c)@on:type:Review#guard:upper|Second]]`
	guards := map[string]collab.GuardConstraint{
		"lower": {Field: "use", Operator: "in", Values: []string{"office", "retail"}},
		"upper": {Field: "use", Operator: "=", Operand: "office"},
	}
	result := collab.AnalyzeWikiMarkdown(md, collab.PokaYokeOptions{ResolveGuard: func(s string) (collab.GuardConstraint, bool) {
		v, ok := guards[s]
		return v, ok
	}})
	if result.Publishable || len(result.Diagnostics) != 1 || result.Diagnostics[0].Code != "GUARD_CONFLICT" || result.Diagnostics[0].Counterexample != "office" {
		t.Fatalf("enum singleton overlap: %+v", result.Diagnostics)
	}
	guards["upper"] = collab.GuardConstraint{Field: "use", Operator: "=", Operand: "industrial"}
	disjoint := collab.AnalyzeWikiMarkdown(md, collab.PokaYokeOptions{ResolveGuard: func(s string) (collab.GuardConstraint, bool) {
		v, ok := guards[s]
		return v, ok
	}})
	if !disjoint.Publishable || len(disjoint.Diagnostics) != 0 {
		t.Fatalf("disjoint enum equality: %+v", disjoint.Diagnostics)
	}
	numeric := map[string]collab.GuardConstraint{
		"lower": {Field: "rate", Operator: ">=", Operand: "0.5"},
		"upper": {Field: "rate", Operator: "=", Operand: "0.5"},
	}
	numResult := collab.AnalyzeWikiMarkdown(md, collab.PokaYokeOptions{ResolveGuard: func(s string) (collab.GuardConstraint, bool) {
		v, ok := numeric[s]
		return v, ok
	}})
	if numResult.Publishable || len(numResult.Diagnostics) != 1 || numResult.Diagnostics[0].Code != "GUARD_CONFLICT" || numResult.Diagnostics[0].Counterexample != "0.5" {
		t.Fatalf("numeric equality overlap changed: %+v", numResult.Diagnostics)
	}
}

func TestPokaYoke_QC059_GuardIntervalWitnessPrecision(t *testing.T) {
	t.Parallel()
	md := `[[state:a*initial|A]] [[state:b*terminal|B]] [[state:c*terminal|C]]
[[transition:first(a->b)@on:type:Review#guard:lower|First]]
[[transition:second(a->c)@on:type:Review#guard:upper|Second]]`
	guards := map[string]collab.GuardConstraint{
		"lower": {Field: "rate", Operator: ">", Operand: "0.1234567"},
		"upper": {Field: "rate", Operator: "<", Operand: "0.1234568"},
	}
	result := collab.AnalyzeWikiMarkdown(md, collab.PokaYokeOptions{ResolveGuard: func(s string) (collab.GuardConstraint, bool) {
		v, ok := guards[s]
		return v, ok
	}})
	for _, d := range result.Diagnostics {
		if d.Code != "GUARD_CONFLICT" {
			continue
		}
		lo, _ := new(big.Rat).SetString(guards["lower"].Operand)
		hi, _ := new(big.Rat).SetString(guards["upper"].Operand)
		v, ok := new(big.Rat).SetString(d.Counterexample)
		if !ok || v.Cmp(lo) <= 0 || v.Cmp(hi) >= 0 {
			t.Fatalf("witness %q is outside the overlap", d.Counterexample)
		}
		return
	}
	t.Fatalf("missing interval conflict: %+v", result.Diagnostics)
}

func TestPokaYoke_QC059_GuardWitnessUnitAndIntegerControl(t *testing.T) {
	t.Parallel()
	md := `[[state:a*initial|A]] [[state:b*terminal|B]] [[state:c*terminal|C]]
[[transition:first(a->b)@on:type:Review#guard:at_least_50|First]]
[[transition:second(a->c)@on:type:Review#guard:at_least_100|Second]]`
	guards := map[string]collab.GuardConstraint{
		"at_least_50":  {Field: "amount", Operator: ">=", Operand: "50万"},
		"at_least_100": {Field: "amount", Operator: ">=", Operand: "100万"},
	}
	result := collab.AnalyzeWikiMarkdown(md, collab.PokaYokeOptions{ResolveGuard: func(s string) (collab.GuardConstraint, bool) {
		v, ok := guards[s]
		return v, ok
	}})
	if len(result.Diagnostics) != 1 || result.Diagnostics[0].Counterexample != "100万" {
		t.Fatalf("integer unit witness changed: %+v", result.Diagnostics)
	}
}

func TestPokaYoke_QC059_ConflictingProcessIdentity(t *testing.T) {
	t.Parallel()
	a := "[[process_meta:process_def:leasing|Leasing]]\n"
	b := "[[process_meta:process_def:renewal|Renewal]]\n"
	s := "[[state:pending*initial|Pending]]"
	x := collab.AnalyzeWikiMarkdown(a+b+s, collab.PokaYokeOptions{})
	y := collab.AnalyzeWikiMarkdown(b+a+s, collab.PokaYokeOptions{})
	if x.Publishable || y.Publishable {
		t.Fatalf("conflicting process identities passed: x=%+v y=%+v", x, y)
	}
	for name, r := range map[string]collab.PokaYokeResult{"x": x, "y": y} {
		found := false
		for _, d := range r.Diagnostics {
			if d.Code != "CONFLICTING_PROCESS_IDENTITY" {
				continue
			}
			found = true
			if d.Position.Line != 2 || len(d.Related) != 1 || d.Related[0].Line != 1 {
				t.Fatalf("%s conflict positions: %+v", name, d)
			}
		}
		if !found {
			t.Fatalf("%s missing conflict diagnostic: %+v", name, r.Diagnostics)
		}
	}
	if x.StateMachine.ProcessDefID != y.StateMachine.ProcessDefID || x.SemanticDigest != y.SemanticDigest {
		t.Fatalf("conflict identity/digest order-dependent: x=%q/%q y=%q/%q", x.StateMachine.ProcessDefID, x.SemanticDigest, y.StateMachine.ProcessDefID, y.SemanticDigest)
	}
	base := "# Leasing\n\n[[entity:person:public|Visible mention]]\n[[process_meta:process_def:leasing|Leasing]]\n[[state:pending*initial|Pending]]\n[[state:done*terminal|Done]]\n[[transition:finish(pending->done)@on:type:Contract|Finish]]\n"
	reordered := "# 契約\n\n[[transition:finish(pending->done)@on:type:Contract|Finish]]\n[[state:done*terminal|Done]]\n[[state:pending*initial|Pending]]\n[[process_meta:process_def:leasing|Leasing]]\n"
	baseResult := collab.AnalyzeWikiMarkdown(base, collab.PokaYokeOptions{})
	reorderedResult := collab.AnalyzeWikiMarkdown(reordered, collab.PokaYokeOptions{})
	if !baseResult.Publishable || !reorderedResult.Publishable || baseResult.StateMachine.ProcessDefID != "process_def:leasing" ||
		baseResult.StateMachine.ProcessDefID != reorderedResult.StateMachine.ProcessDefID || baseResult.SemanticDigest == "" || baseResult.SemanticDigest != reorderedResult.SemanticDigest {
		t.Fatalf("single declaration control changed: base=%+v reordered=%+v", baseResult, reorderedResult)
	}
}

func TestPokaYoke_QC059_RestrictedDigestProjection(t *testing.T) {
	t.Parallel()
	md := "# Public graph\n\n[[process_meta:process_def:private_graph_canary|Leasing policy]]\n[[state:pending*initial|Pending]]\n[[state:signed*terminal|Signed]]\n[[transition:sign(pending->signed)@on:type:Contract|Sign]]\n"
	trusted := collab.AnalyzeWikiMarkdown(md, collab.PokaYokeOptions{})
	if trusted.SemanticDigest == "" || !trusted.Publishable {
		t.Fatalf("trusted view missing digest: %+v", trusted)
	}
	allowed := collab.RedactionContext{EntityID: "process_def:visible", Policy: stage7Policy{}}
	allowedResult := collab.AnalyzeWikiMarkdown(md, collab.PokaYokeOptions{Redaction: &allowed})
	if allowedResult.SemanticDigest != trusted.SemanticDigest {
		t.Fatalf("unrestricted view digest changed: %q vs %q", allowedResult.SemanticDigest, trusted.SemanticDigest)
	}
	denied := collab.RedactionContext{EntityID: "process_def:visible", Policy: stage7Policy{entities: []string{"process_def:private_graph_canary"}}}
	deniedResult := collab.AnalyzeWikiMarkdown(md, collab.PokaYokeOptions{Redaction: &denied})
	if deniedResult.SemanticDigest != "" {
		t.Fatalf("restricted digest leaked protected semantics: %q", deniedResult.SemanticDigest)
	}
	reordered := "# 契約\n\n[[transition:sign(pending->signed)@on:type:Contract|Sign]]\n[[state:signed*terminal|Signed]]\n[[state:pending*initial|Pending]]\n[[process_meta:process_def:private_graph_canary|Leasing policy]]\n"
	reorderedTrusted := collab.AnalyzeWikiMarkdown(reordered, collab.PokaYokeOptions{})
	if reorderedTrusted.SemanticDigest == "" || reorderedTrusted.SemanticDigest != trusted.SemanticDigest {
		t.Fatalf("CE-09 trusted digest changed: %q vs %q", reorderedTrusted.SemanticDigest, trusted.SemanticDigest)
	}
}

func TestPokaYoke_QC059_RestrictedDiagnosticProvenance(t *testing.T) {
	t.Parallel()
	md := `[[state:a*initial|A]] [[state:b*terminal|B]] [[state:c*terminal|C]]
[[transition:first(a->b)@on:type:Review#guard:first|First]]
[[transition:second(a->c)@on:type:Review#guard:second|Second]]`
	guards := map[string]collab.GuardConstraint{
		"first":  {Field: "use", Operator: "in", Values: []string{"office", "retail"}},
		"second": {Field: "use", Operator: "=", Operand: "office"},
	}
	resolve := func(s string) (collab.GuardConstraint, bool) {
		v, ok := guards[s]
		return v, ok
	}
	authorizedCtx := collab.RedactionContext{EntityID: "process_def:doc", Policy: stage7Policy{}}
	authorized := collab.AnalyzeWikiMarkdown(md, collab.PokaYokeOptions{ResolveGuard: resolve, Redaction: &authorizedCtx})
	if len(authorized.Diagnostics) != 1 || authorized.Diagnostics[0].Code != "GUARD_CONFLICT" || authorized.Diagnostics[0].Counterexample != "office" {
		t.Fatalf("authorized diagnostic: %+v", authorized.Diagnostics)
	}
	authMsg := authorized.Diagnostics[0].Message
	for _, want := range []string{"first", "second", "a", "type:Review", "office"} {
		if !strings.Contains(authMsg, want) {
			t.Fatalf("authorized message missing %q: %q", want, authMsg)
		}
	}
	restrictedCtx := collab.RedactionContext{EntityID: "process_def:doc", Policy: stage7Policy{rules: []string{"first"}}}
	restricted := collab.AnalyzeWikiMarkdown(md, collab.PokaYokeOptions{ResolveGuard: resolve, Redaction: &restrictedCtx})
	if len(restricted.Diagnostics) != 1 {
		t.Fatalf("restricted diagnostic count: %+v", restricted.Diagnostics)
	}
	diag := restricted.Diagnostics[0]
	if diag.Code != "GUARD_CONFLICT" || diag.Severity != "error" {
		t.Fatalf("restricted diagnostic code/severity changed: %+v", diag)
	}
	if diag.Counterexample != "" || strings.Contains(diag.Message, "office") {
		t.Fatalf("restricted diagnostic leaked private witness: %+v", diag)
	}
	for _, want := range []string{`transitions "first" and "second"`, `on (a, type:Review)`, `guards "[REDACTED]" and "second"`} {
		if !strings.Contains(diag.Message, want) {
			t.Fatalf("restricted message lost public provenance %q: %q", want, diag.Message)
		}
	}
}

func TestPokaYoke_QC059_RedactionFenceMalformedReference(t *testing.T) {
	t.Parallel()
	md := "~~~hcl\n[[role:reviewer->type:private_fenced_canary]]\nordinary display text\n~~~\n"
	ctx := collab.RedactionContext{EntityID: "process_def:doc", Policy: stage7Policy{entities: []string{"type:private_fenced_canary"}}}
	redacted, changed := collab.RedactWikiMarkdown(md, ctx)
	if !changed || strings.Contains(redacted, "type:private_fenced_canary") || !strings.Contains(redacted, "[REDACTED]") {
		t.Fatalf("malformed fenced capsule not redacted: %q", redacted)
	}
	for _, want := range []string{"~~~hcl", "ordinary display text", "~~~"} {
		if !strings.Contains(redacted, want) {
			t.Fatalf("fence text lost %q: %q", want, redacted)
		}
	}
	parsed, diags := collab.ParseWikiMarkdown(md, nil)
	if len(parsed) != 0 || len(diags) != 0 {
		t.Fatalf("display fence produced declarations: %+v / %+v", parsed, diags)
	}
}
