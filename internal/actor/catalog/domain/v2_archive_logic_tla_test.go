//go:build with_tla

package domain_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/tlcrunner"
	"github.com/lonegunmanb/erya/tools/specgen"
	"github.com/lonegunmanb/erya/tools/tla2tools"
)

func TestCatalogActor_ArchivePeerLink_TLCCounterexample(t *testing.T) {
	t.Parallel()
	ir, err := specgen.LoadAndValidate("../../../../contracts/actors/peerlink/peer_link_spec.go")
	if err != nil {
		t.Fatal(err)
	}
	model, cfg, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	checkArchivePeerLinkCounterexample(t, string(model), cfg)
}

func checkArchivePeerLinkCounterexample(t *testing.T, model string, cfg []byte) {
	t.Helper()
	// Preserve every control field except status, including any history field
	// used in the property. The mutant still satisfies the existing ACTIVE invariants.
	_, varsText, _ := strings.Cut(model, "\nvars == <<")
	varsText, _, _ = strings.Cut(varsText, ">>")
	vars := strings.Split(varsText, ",")
	for i := range vars {
		vars[i] = strings.TrimSpace(vars[i])
	}
	if !slices.Contains(vars, "status") || len(vars) < 2 {
		t.Fatalf("cannot find PeerLink state variables in vars: %q", varsText)
	}
	vars = slices.DeleteFunc(vars, func(name string) bool { return name == "status" })
	mutant := strings.Replace(model, "\nRestoreEntity_RPC ==\n", "\nOriginalRestoreEntity_RPC ==\n", 1)
	mutant = strings.Replace(mutant, "\nNext ==\n", `
RestoreEntity_RPC ==
    \/ OriginalRestoreEntity_RPC
    \/ /\ status = "REVOKED"
       /\ status' = "ACTIVE"
       /\ version > 0
       /\ source_approved
       /\ UNCHANGED <<`+strings.Join(vars, ", ")+`>>

Next ==
`, 1)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "PeerLink.tla"), []byte(mutant), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "PeerLink.cfg"), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := tlcrunner.Verify(ctx, tlcrunner.Options{
		SpecName: "PeerLink", SpecDir: dir,
		JarPath: tla2tools.ResolveJarPath("../../../../tools/tla/tla2tools.jar"),
	})
	if err == nil {
		t.Fatal("TLC accepted a restore that reactivated a revoked link")
	}
	report := err.Error()
	violatedProperty := strings.Contains(report, noPeerLinkResurrection+" is violated") ||
		strings.Contains(report, "Temporal properties were violated")
	revoked := strings.LastIndex(report, `status = "REVOKED"`)
	active := strings.LastIndex(report, `status = "ACTIVE"`)
	if !violatedProperty || revoked < 0 || active <= revoked {
		t.Fatalf("want a no-resurrection counterexample from REVOKED to ACTIVE: %v", err)
	}

}
