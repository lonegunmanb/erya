package specgen_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/tlcrunner"
	"github.com/lonegunmanb/erya/tools/specgen"
	"github.com/lonegunmanb/erya/tools/tla2tools"
)

func formalJarPath(t *testing.T) string {
	t.Helper()
	jar := tla2tools.ResolveJarPath(filepath.Join("..", "tla", "tla2tools.jar"))
	if _, err := os.Stat(jar); err != nil {
		t.Fatalf("pinned tla2tools.jar missing at %s: %v", jar, err)
	}
	return jar
}

func formalCloneIR(t *testing.T, ir *specgen.ActorSpecIR) *specgen.ActorSpecIR {
	t.Helper()
	raw, err := json.Marshal(ir)
	if err != nil {
		t.Fatalf("marshal IR clone: %v", err)
	}
	var clone specgen.ActorSpecIR
	if err := json.Unmarshal(raw, &clone); err != nil {
		t.Fatalf("unmarshal IR clone: %v", err)
	}
	return &clone
}

func formalAction(t *testing.T, ir *specgen.ActorSpecIR, name string) *specgen.ActionIR {
	t.Helper()
	for i := range ir.Actions {
		if ir.Actions[i].Name == name {
			return &ir.Actions[i]
		}
	}
	t.Fatalf("action %q not found", name)
	return nil
}

func formalWriteModel(t *testing.T, dir, name string, tlaBytes, cfgBytes []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name+".tla"), tlaBytes, 0o644); err != nil {
		t.Fatalf("write .tla: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".cfg"), cfgBytes, 0o644); err != nil {
		t.Fatalf("write .cfg: %v", err)
	}
}

func formalVerify(t *testing.T, ir *specgen.ActorSpecIR, force bool) (*tlcrunner.Result, time.Duration, error) {
	t.Helper()
	tlaBytes, cfgBytes, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{})
	if err != nil {
		t.Fatalf("GenerateTLA: %v", err)
	}
	dir := t.TempDir()
	formalWriteModel(t, dir, "WorkerTicket", tlaBytes, cfgBytes)
	opts := tlcrunner.Options{
		SpecName:   "WorkerTicket",
		SpecDir:    dir,
		JarPath:    formalJarPath(t),
		LockFile:   filepath.Join(dir, "proofs.lock.json"),
		RuntimeBin: "java",
		Workers:    1,
		Force:      force,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	start := time.Now()
	res, err := tlcrunner.Verify(ctx, opts)
	return res, time.Since(start), err
}

func TestFormal_PositiveSpecPassesTLCAndHitsLockCache(t *testing.T) {
	ir := tlaTestLoadFixture(t)
	tlaBytes, cfgBytes, err := specgen.GenerateTLA(ir, specgen.TLAGenOptions{})
	if err != nil {
		t.Fatalf("GenerateTLA: %v", err)
	}
	dir := t.TempDir()
	formalWriteModel(t, dir, "WorkerTicket", tlaBytes, cfgBytes)
	opts := tlcrunner.Options{
		SpecName:   "WorkerTicket",
		SpecDir:    dir,
		JarPath:    formalJarPath(t),
		LockFile:   filepath.Join(dir, "proofs.lock.json"),
		RuntimeBin: "java",
		Workers:    2,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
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
	if _, err := os.Stat(opts.LockFile); err != nil {
		t.Fatalf("lock file not written after successful TLC: %v", err)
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
}

func TestFormal_NegativeControlsMustFailTLC(t *testing.T) {
	t.Parallel()
	base := tlaTestLoadFixture(t)

	t.Run("cleanupKeepsInFlightWhileIdleViolatesInvariant", func(t *testing.T) {
		t.Parallel()
		ir := formalCloneIR(t, base)
		dispatch := formalAction(t, ir, "Dispatch")
		mutated := false
		for si := 1; si < len(dispatch.Stages); si++ {
			for sti := range dispatch.Stages[si].Stmts {
				st := &dispatch.Stages[si].Stmts[sti]
				if st.Kind == specgen.StmtAssignCtrl && st.TargetField == "InFlight" &&
					st.Expr != nil && st.Expr.Kind == specgen.ExprLitString && st.Expr.StrVal == "none" {
					st.Expr = &specgen.ExprIR{Kind: specgen.ExprLitString, StrVal: "t1"}
					mutated = true
				}
			}
		}
		if !mutated {
			t.Fatal("failed to locate Dispatch InFlight cleanup assignment")
		}
		if _, _, err := formalVerify(t, ir, false); err == nil {
			t.Fatal("mutated model should fail TLC invariant")
		} else if !strings.Contains(err.Error(), "Invariant") || !strings.Contains(err.Error(), "is violated") {
			t.Fatalf("expected Invariant violation, got: %v", err)
		}
	})

	t.Run("removingSubmitWakeSelfViolatesLiveness", func(t *testing.T) {
		t.Parallel()
		ir := formalCloneIR(t, base)
		submit := formalAction(t, ir, "Submit")
		if len(submit.Stages) == 0 {
			t.Fatal("Submit has no stages")
		}
		submit.Stages[0].Cut = specgen.CutEndOfTurn
		submit.Stages[0].CutStmt = nil
		submit.Stages[0].CutGuard = nil
		if _, _, err := formalVerify(t, ir, false); err == nil {
			t.Fatal("mutated model should fail TLC liveness")
		} else if !strings.Contains(err.Error(), "Temporal properties were violated") {
			t.Fatalf("expected Temporal properties violation, got: %v", err)
		}
	})

	t.Run("falseDispatchReentryRequireCausesDeadlock", func(t *testing.T) {
		t.Parallel()
		ir := formalCloneIR(t, base)
		dispatch := formalAction(t, ir, "Dispatch")
		mutated := false
		for si := range dispatch.Stages {
			stage := &dispatch.Stages[si]
			if si == 0 {
				continue
			}
			for sti := range stage.Stmts {
				st := &stage.Stmts[sti]
				if st.Kind == specgen.StmtRequire {
					st.Expr = &specgen.ExprIR{Kind: specgen.ExprLitBool, BoolVal: false}
					mutated = true
					break
				}
			}
			if mutated {
				break
			}
		}
		if !mutated {
			t.Fatal("failed to locate Dispatch reentry Require")
		}
		if _, _, err := formalVerify(t, ir, false); err == nil {
			t.Fatal("mutated model should deadlock")
		} else if !strings.Contains(err.Error(), "Deadlock reached") {
			t.Fatalf("expected Deadlock reached, got: %v", err)
		}
	})

	t.Run("invalidPhaseEnumViolatesTypeOK", func(t *testing.T) {
		t.Parallel()
		ir := formalCloneIR(t, base)
		dispatch := formalAction(t, ir, "Dispatch")
		mutated := false
		if len(dispatch.Stages) > 0 {
			for sti := range dispatch.Stages[0].Stmts {
				st := &dispatch.Stages[0].Stmts[sti]
				if st.Kind == specgen.StmtAssignCtrl && st.TargetField == "Phase" {
					st.Expr = &specgen.ExprIR{Kind: specgen.ExprEnumConst, Ident: "Bogus", StrVal: "BOGUS"}
					mutated = true
				}
			}
		}
		if !mutated {
			t.Fatal("failed to locate Dispatch Phase assignment")
		}
		if _, _, err := formalVerify(t, ir, false); err == nil {
			t.Fatal("mutated model should fail TypeOK")
		} else if !strings.Contains(err.Error(), "Invariant TypeOK is violated") {
			t.Fatalf("expected TypeOK violation, got: %v", err)
		}
	})
}
