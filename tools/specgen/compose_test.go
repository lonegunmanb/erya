package specgen_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/tlcrunner"
	"github.com/lonegunmanb/erya/tools/specgen"
)

func composeEryaPath(t *testing.T) string {
	t.Helper()
	path := filepath.Join("..", "..", "contracts", "actors", "erya_cluster_compose.go")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("compose contract missing at %s: %v", path, err)
	}
	return path
}

func composeLoadErya(t *testing.T) *specgen.ComposeIR {
	t.Helper()
	ir, err := specgen.LoadAndValidateCompose(composeEryaPath(t))
	if err != nil {
		t.Fatalf("LoadAndValidateCompose: %v", err)
	}
	return ir
}

func composeRuntimeBin(t *testing.T) string {
	t.Helper()
	if explicit := strings.TrimSpace(os.Getenv("ERYA_TLC_RUNTIME")); explicit != "" {
		return explicit
	}
	for _, kind := range []string{"docker", "podman"} {
		path, err := exec.LookPath(kind)
		if err != nil {
			continue
		}
		if composeRuntimeProbe(path, "info") &&
			composeRuntimeProbe(path, "image", "inspect", tlcrunner.DefaultJavaImage) {
			return kind
		}
	}
	if path, err := exec.LookPath("java"); err == nil && composeRuntimeProbe(path, "-version") {
		return "java"
	}
	t.Fatalf("compose TLC checks require docker or podman with image %s, or local java (set ERYA_TLC_RUNTIME to override)", tlcrunner.DefaultJavaImage)
	return ""
}

func composeRuntimeProbe(path string, args ...string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, path, args...).Run() == nil
}

func composeVerifyTLA(t *testing.T, name string, tlaBytes, cfgBytes []byte, dir string) (*tlcrunner.Result, error) {
	t.Helper()
	formalWriteModel(t, dir, name, tlaBytes, cfgBytes)
	opts := tlcrunner.Options{
		SpecName:   name,
		SpecDir:    dir,
		JarPath:    formalJarPath(t),
		LockFile:   filepath.Join(dir, "proofs.lock.json"),
		RuntimeBin: composeRuntimeBin(t),
		Workers:    1,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	return tlcrunner.Verify(ctx, opts)
}

func TestCompose_EryaClusterPassesRealTLCAndLockCache(t *testing.T) {
	ir := composeLoadErya(t)
	if ir.Name != "EryaCluster" || ir.MaxInFlight != 2 {
		t.Fatalf("compose header = (%q, %d), want (EryaCluster, 2)", ir.Name, ir.MaxInFlight)
	}
	if len(ir.Members) != 3 {
		t.Fatalf("members = %d, want 3", len(ir.Members))
	}
	if len(ir.Channels) != 3 {
		t.Fatalf("channels = %d, want 3", len(ir.Channels))
	}

	tlaBytes, cfgBytes, err := specgen.GenerateComposeTLA(ir)
	if err != nil {
		t.Fatalf("GenerateComposeTLA: %v", err)
	}
	tla := string(tlaBytes)
	cfg := string(cfgBytes)
	for _, want := range []string{
		"---- MODULE EryaCluster ----",
		"MaxInFlight == 2",
		"TotalOutstanding == outbox_ch_space_to_journal + outbox_ch_catalog_to_journal + outbox_ch_space_to_catalog",
		"space_revision",
		"CommitSpaceRevision",
		"ProgressSteps",
		"WF_vars(ProgressSteps)",
		"QuiescentIdle",
		"AllObligationsDispatched",
		"AllOutboxDrained",
		"AllAckedDelivered",
		"ProjectionDelivered",
		"PipelineConverged",
		"LiveCrossActorPipelineConverges",
		"WF_vars(Deliver_ch_space_to_journal)",
		"WF_vars(Ack_ch_space_to_journal)",
		"InvOutstandingWithinMaxInFlight",
		"InvAckedNeverExceedsDelivered",
		"InvJournalCursorMatchesAckedOutbox",
		"LiveAllOutboxEventuallyDrained",
	} {
		if !strings.Contains(tla, want) {
			t.Errorf("generated TLA missing %q", want)
		}
	}
	for _, id := range []string{
		"ch_space_to_journal", "ch_catalog_to_journal", "ch_space_to_catalog",
	} {
		for _, prefix := range []string{"obligated_", "outbox_", "acked_", "delivered_"} {
			if !strings.Contains(tla, prefix+id) {
				t.Errorf("generated TLA missing channel variable %s%s", prefix, id)
			}
		}
		if !strings.Contains(tla, "/\\ acked_"+id+" > 0") {
			t.Errorf("generated TLA missing positive settlement condition acked_%s > 0", id)
		}
	}
	for _, want := range []string{
		"SPECIFICATION Spec",
		"INVARIANT TypeOK",
		"INVARIANT InvOutstandingWithinMaxInFlight",
		"INVARIANT InvAckedNeverExceedsDelivered",
		"INVARIANT InvJournalCursorMatchesAckedOutbox",
		"PROPERTY LiveAllOutboxEventuallyDrained",
		"PROPERTY LiveCrossActorPipelineConverges",
	} {
		if !strings.Contains(cfg, want) {
			t.Errorf("generated cfg missing %q", want)
		}
	}
	if strings.Contains(cfg, "CONSTRAINT") {
		t.Fatalf("generated cfg must contain zero CONSTRAINT directives:\n%s", cfg)
	}

	dir := t.TempDir()
	opts := tlcrunner.Options{
		SpecName:   "EryaCluster",
		SpecDir:    dir,
		JarPath:    formalJarPath(t),
		LockFile:   filepath.Join(dir, "proofs.lock.json"),
		RuntimeBin: composeRuntimeBin(t),
		Workers:    1,
	}
	formalWriteModel(t, dir, "EryaCluster", tlaBytes, cfgBytes)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	first, err := tlcrunner.Verify(ctx, opts)
	if err != nil {
		t.Fatalf("first tlcrunner.Verify failed: %v", err)
	}
	if first == nil {
		t.Fatal("first Verify returned nil result")
	}
	if first.CacheHit {
		t.Fatal("first Verify must not be a cache hit")
	}
	if first.DistinctStates <= 10 {
		t.Fatalf("DistinctStates = %d, want > 10", first.DistinctStates)
	}
	if first.StatesGenerated <= 0 {
		t.Fatalf("StatesGenerated = %d, want > 0", first.StatesGenerated)
	}
	if len(first.SHA256) != 64 {
		t.Fatalf("SHA256 = %q, want 64 hex chars", first.SHA256)
	}
	if _, statErr := os.Stat(opts.LockFile); statErr != nil {
		t.Fatalf("lock file not written after successful TLC: %v", statErr)
	}

	opts.Force = false
	start := time.Now()
	second, err := tlcrunner.Verify(ctx, opts)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("second tlcrunner.Verify failed: %v", err)
	}
	if second == nil || !second.CacheHit {
		t.Fatalf("second Verify CacheHit = %v, want true", second != nil && second.CacheHit)
	}
	if elapsed >= 500*time.Millisecond {
		t.Fatalf("cached Verify took %v, want < 500ms", elapsed)
	}
	if second.SHA256 != first.SHA256 {
		t.Fatalf("cache SHA256 = %q, want %q", second.SHA256, first.SHA256)
	}
}

func TestCompose_GeneratedTLAMatchesCommittedSpec(t *testing.T) {
	t.Parallel()
	ir := composeLoadErya(t)
	tlaBytes, cfgBytes, err := specgen.GenerateComposeTLA(ir)
	if err != nil {
		t.Fatalf("GenerateComposeTLA: %v", err)
	}
	dir := filepath.Join("..", "..", "verification", "tla", "generated")
	for name, want := range map[string][]byte{
		"EryaCluster.tla": tlaBytes,
		"EryaCluster.cfg": cfgBytes,
	} {
		got, readErr := os.ReadFile(filepath.Join(dir, name))
		if readErr != nil {
			t.Fatalf("read committed %s: %v", name, readErr)
		}
		if string(got) != string(want) {
			t.Fatalf("committed %s drifted from specgen --compose output; regenerate via go run ./scripts/verify-tla.go", name)
		}
	}
}

func TestCompose_NegativeControlBrokenAckFailsTLC(t *testing.T) {
	t.Parallel()
	baseIR := composeLoadErya(t)
	baseTLA, baseCFG, err := specgen.GenerateComposeTLA(baseIR)
	if err != nil {
		t.Fatalf("GenerateComposeTLA: %v", err)
	}
	baseTLAStr := string(baseTLA)
	cases := []struct {
		name      string
		old       string
		new       string
		wantError string
		cfg       string
	}{
		{
			name:      "ackedExceedsDelivered",
			old:       "    /\\ acked_ch_space_to_journal < delivered_ch_space_to_journal\n",
			new:       "    /\\ acked_ch_space_to_journal <= delivered_ch_space_to_journal\n",
			wantError: "is violated",
		},
		{
			name:      "disconnectedTargetDelivery",
			old:       "    /\\ delivered_ch_space_to_journal < (acked_ch_space_to_journal + outbox_ch_space_to_journal)\n",
			new:       "    /\\ FALSE\n",
			wantError: "Temporal properties were violated",
		},
		{
			name:      "missingSpaceToCatalogDispatch",
			old:       "    \\/ Enqueue_ch_space_to_catalog\n",
			new:       "",
			wantError: "Temporal properties were violated",
			cfg:       "SPECIFICATION Spec\nPROPERTY LiveCrossActorPipelineConverges\n",
		},
		{
			name:      "suppressedJournalObligation",
			old:       "    /\\ obligated_ch_space_to_journal' = 1\n",
			new:       "    /\\ obligated_ch_space_to_journal' = 0\n",
			wantError: "Temporal properties were violated",
			cfg:       "SPECIFICATION Spec\nPROPERTY LiveCrossActorPipelineConverges\n",
		},
		{
			name:      "suppressedSpaceToCatalogObligation",
			old:       "    /\\ obligated_ch_space_to_catalog' = 1\n",
			new:       "    /\\ obligated_ch_space_to_catalog' = 0\n",
			wantError: "Temporal properties were violated",
			cfg:       "SPECIFICATION Spec\nPROPERTY LiveCrossActorPipelineConverges\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !strings.Contains(baseTLAStr, tc.old) {
				t.Fatalf("base TLA missing mutation point %q", tc.old)
			}
			badTLA := []byte(strings.Replace(baseTLAStr, tc.old, tc.new, 1))
			cfgBytes := baseCFG
			if tc.cfg != "" {
				cfgBytes = []byte(tc.cfg)
			}
			res, verifyErr := composeVerifyTLA(t, "EryaCluster", badTLA, cfgBytes, t.TempDir())
			if verifyErr == nil {
				t.Fatalf("mutated model unexpectedly passed TLC: %+v", res)
			}
			if !strings.Contains(verifyErr.Error(), tc.wantError) {
				t.Fatalf("expected %q in TLC error, got: %v", tc.wantError, verifyErr)
			}
		})
	}
}

func composeMinimalSource(name string) string {
	return `package actors

//erya:compose name=` + name + ` max_in_flight=2
//erya:member name=Space spec=contracts/actors/space/space_spec.go
//erya:member name=SpaceCatalog spec=contracts/actors/catalog/space_catalog_spec.go
//erya:member name=EventJournal spec=contracts/actors/journal/event_journal_spec.go
//erya:channel name=SpaceToJournal from=Space to=EventJournal boundary=SPACE_TO_JOURNAL method=AppendBatch
`
}

func composeBaseSource() string { return composeMinimalSource("TestCluster") }

func composeLineOf(content, needle string) int {
	for i, line := range strings.Split(content, "\n") {
		if strings.Contains(line, needle) {
			return i + 1
		}
	}
	return 0
}

func composeLastLineOf(content, needle string) int {
	last := 0
	for i, line := range strings.Split(content, "\n") {
		if strings.Contains(line, needle) {
			last = i + 1
		}
	}
	return last
}

func composeWriteTemp(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "compose.go")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write temp compose: %v", err)
	}
	return path
}

func TestCompose_EryaClusterRequiresDirectJournalAndProjectionChannels(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(composeEryaPath(t))
	if err != nil {
		t.Fatalf("read EryaCluster compose contract: %v", err)
	}
	cases := []struct {
		name       string
		removeLine string
		needle     string
	}{
		{
			name:       "omittedSpaceToJournal",
			removeLine: "//erya:channel name=SpaceToJournal from=Space to=EventJournal boundary=SPACE_TO_JOURNAL method=AppendBatch",
			needle:     "direct Space-to-journal",
		},
		{
			name:       "omittedCatalogToJournal",
			removeLine: "//erya:channel name=CatalogToJournal from=SpaceCatalog to=EventJournal boundary=SPACE_TO_JOURNAL method=AppendBatch",
			needle:     "direct Catalog-to-journal",
		},
		{
			name:       "omittedSpaceToCatalog",
			removeLine: "//erya:channel name=SpaceToCatalog from=Space to=SpaceCatalog boundary=SPACE_TO_CATALOG method=SyncFootprint",
			needle:     "Space-to-catalog",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			content := strings.Replace(string(raw), tc.removeLine+"\n", "", 1)
			if content == string(raw) {
				t.Fatalf("test bug: declaration %q not found in contract", tc.removeLine)
			}
			path := composeWriteTemp(t, content)
			ir, loadErr := specgen.LoadAndValidateCompose(path)
			if loadErr == nil {
				t.Fatalf("LoadAndValidateCompose unexpectedly accepted omitted declaration: %+v", ir)
			}
			msg := loadErr.Error()
			if !strings.Contains(msg, "[SPEC007]") || !strings.Contains(msg, tc.needle) {
				t.Fatalf("error = %v, want [SPEC007] mentioning %q", loadErr, tc.needle)
			}
		})
	}

	base := composeLoadErya(t)
	for _, omitName := range []string{"SpaceToJournal", "CatalogToJournal", "SpaceToCatalog"} {
		t.Run("generatorRejects_"+omitName, func(t *testing.T) {
			clone := *base
			clone.Channels = nil
			for _, ch := range base.Channels {
				if ch.Name != omitName {
					clone.Channels = append(clone.Channels, ch)
				}
			}
			if _, _, genErr := specgen.GenerateComposeTLA(&clone); genErr == nil {
				t.Fatalf("GenerateComposeTLA unexpectedly accepted model without %s", omitName)
			} else if !strings.Contains(genErr.Error(), "[SPEC007]") {
				t.Fatalf("generator error missing [SPEC007]: %v", genErr)
			}
		})
	}
}

func TestPreflightModuleNames_RejectsCaseFoldedCollision(t *testing.T) {
	t.Parallel()
	specPath := filepath.Join("..", "..", "contracts", "actors", "space", "space_spec.go")
	cases := []struct {
		name        string
		composeName string
		previous    string
	}{
		{name: "exactDuplicate", composeName: "Space", previous: "Space"},
		{name: "caseFoldedAlias", composeName: "space", previous: "Space"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := composeWriteTemp(t, composeMinimalSource(tc.composeName))
			err := specgen.PreflightModuleNames([]string{specPath}, []string{path})
			if err == nil {
				t.Fatal("PreflightModuleNames unexpectedly accepted colliding module output names")
			}
			msg := err.Error()
			for _, want := range []string{"duplicate TLA module output name", tc.previous, tc.composeName, specPath, path} {
				if !strings.Contains(msg, want) {
					t.Fatalf("preflight error missing %q: %v", want, err)
				}
			}
			entries, readErr := os.ReadDir(filepath.Dir(path))
			if readErr != nil {
				t.Fatalf("read temp dir: %v", readErr)
			}
			if len(entries) != 1 || entries[0].Name() != "compose.go" {
				t.Fatalf("preflight wrote unexpected files: %v", entries)
			}
		})
	}
}

func TestCompose_IgnoresInactiveDirectives(t *testing.T) {
	t.Parallel()
	base := composeBaseSource()
	ghostChannel := "//erya:channel name=GhostChannel from=Space to=EventJournal boundary=SPACE_TO_JOURNAL method=AppendBatch"
	cases := []struct {
		name    string
		content string
	}{
		{
			name:    "blockCommentedChannel",
			content: base + "/*\n" + ghostChannel + "\n*/\n",
		},
		{
			name:    "singleLineBlockCommentUnknownDirective",
			content: base + "/* //erya:chanel name=Typo */\n",
		},
		{
			name: "stringLiteralDirective",
			content: strings.Replace(base, "package actors\n",
				"package actors\n\nvar inactiveDirective = \""+ghostChannel+"\"\n", 1),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := composeWriteTemp(t, tc.content)
			ir, err := specgen.LoadAndValidateCompose(path)
			if err != nil {
				t.Fatalf("LoadAndValidateCompose: %v", err)
			}
			if len(ir.Channels) != 1 || ir.Channels[0].Name != "SpaceToJournal" {
				t.Fatalf("active channels = %+v, want only SpaceToJournal", ir.Channels)
			}
		})
	}
}

func TestCompose_Adversarial(t *testing.T) {
	t.Parallel()
	base := composeBaseSource()
	validChannel := "//erya:channel name=SpaceToJournal from=Space to=EventJournal boundary=SPACE_TO_JOURNAL method=AppendBatch"
	cases := []struct {
		name     string
		content  string
		needle   string
		lineSeek string
		lastLine bool
	}{
		{
			name:     "unknownFromMember",
			content:  strings.Replace(base, "from=Space to=EventJournal", "from=Ghost to=EventJournal", 1),
			needle:   "unknown from member",
			lineSeek: "from=Ghost",
		},
		{
			name:     "unknownToMember",
			content:  strings.Replace(base, "to=EventJournal", "to=Ghost", 1),
			needle:   "unknown to member",
			lineSeek: "to=Ghost",
		},
		{
			name:     "fromDoesNotEmitBoundary",
			content:  strings.Replace(base, "boundary=SPACE_TO_JOURNAL", "boundary=CATALOG_TO_SPACE", 1),
			needle:   "does not emit",
			lineSeek: "boundary=CATALOG_TO_SPACE",
		},
		{
			name:     "fromDoesNotEmitMethod",
			content:  strings.Replace(base, "method=AppendBatch", "method=BogusMethod", 1),
			needle:   "does not emit",
			lineSeek: "method=BogusMethod",
		},
		{
			name:     "duplicateChannelName",
			content:  base + validChannel + "\n",
			needle:   "duplicate channel name",
			lineSeek: "name=SpaceToJournal",
			lastLine: true,
		},
		{
			name:     "normalizedChannelCollision",
			content:  base + "//erya:channel name=space_to_journal from=Space to=EventJournal boundary=SPACE_TO_JOURNAL method=AppendBatch\n",
			needle:   "normalizes to colliding TLA identifier",
			lineSeek: "name=space_to_journal",
			lastLine: true,
		},
		{
			name:     "duplicateMemberName",
			content:  strings.Replace(base, "//erya:channel", "//erya:member name=Space spec=contracts/actors/space/space_spec.go\n//erya:channel", 1),
			needle:   "duplicate member name",
			lineSeek: "//erya:member name=Space",
			lastLine: true,
		},
		{
			name:     "malformedDirectiveToken",
			content:  base + "//erya:channel name\n",
			needle:   "malformed compose directive token",
			lineSeek: "//erya:channel name",
			lastLine: true,
		},
		{
			name:     "unknownComposeDirective",
			content:  base + "//erya:chanel name=Typo\n",
			needle:   "unknown compose directive",
			lineSeek: "erya:chanel",
		},
		{
			name:     "invalidMaxInFlight",
			content:  strings.Replace(base, "max_in_flight=2", "max_in_flight=0", 1),
			needle:   "max_in_flight",
			lineSeek: "erya:compose",
		},
		{
			name:     "missingComposeDirective",
			content:  strings.Replace(base, "//erya:compose name=TestCluster max_in_flight=2\n", "", 1),
			needle:   "missing erya:compose",
			lineSeek: "package actors",
		},
		{
			name:     "unknownComposeField",
			content:  strings.Replace(base, "max_in_flight=2", "max_in_flight=2 typo=1", 1),
			needle:   "unknown compose directive field",
			lineSeek: "erya:compose",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := composeWriteTemp(t, tc.content)
			ir, err := specgen.LoadAndValidateCompose(path)
			if err == nil {
				t.Fatalf("LoadAndValidateCompose unexpectedly succeeded: %+v", ir)
			}
			msg := err.Error()
			if !strings.Contains(msg, "[SPEC007]") {
				t.Fatalf("error missing [SPEC007]: %v", err)
			}
			if !strings.Contains(msg, tc.needle) {
				t.Fatalf("error missing %q: %v", tc.needle, err)
			}
			wantLine := composeLineOf(tc.content, tc.lineSeek)
			if tc.lastLine {
				wantLine = composeLastLineOf(tc.content, tc.lineSeek)
			}
			if wantLine <= 0 {
				t.Fatalf("test bug: line seek %q not found", tc.lineSeek)
			}
			if !strings.Contains(msg, fmt.Sprintf(":%d:1: [SPEC007]", wantLine)) {
				t.Fatalf("error should cite line %d, got: %v", wantLine, err)
			}
		})
	}
}
