package tlcrunner

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestContainerRunArgs_BindMountsJarAndSpecReadOnly(t *testing.T) {
	jarPath := filepath.Join(t.TempDir(), "tla2tools.jar")
	specDir := t.TempDir()

	args := containerRunArgs(jarPath, specDir, DefaultJavaImage, "CounterPass", 2)

	wantJarMount := "type=bind,source=" + filepath.ToSlash(jarPath) + ",target=/tla/tla2tools.jar,readonly"
	wantSpecMount := "type=bind,source=" + filepath.ToSlash(specDir) + ",target=/work,readonly"
	for _, want := range []string{wantJarMount, wantSpecMount, DefaultJavaImage, "/tla/tla2tools.jar", "CounterPass.tla"} {
		if !slices.Contains(args, want) {
			t.Fatalf("container args missing %q: %v", want, args)
		}
	}
	if strings.Contains(strings.Join(args, " "), "/bin/sh") || strings.Contains(strings.Join(args, " "), " -c ") {
		t.Fatalf("container args must use an explicit argument vector without a shell: %v", args)
	}
}

func TestStageContainerJar_StagesCopiesForCrossUIDAccess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix cross-UID jar readability is not observable on Windows")
	}
	payload := []byte("pinned-tla-jar-bytes")
	tests := []struct {
		name      string
		fileMode  os.FileMode
		dirMode   os.FileMode
		wantStage bool
	}{
		{name: "owner-only jar staged", fileMode: 0o600, dirMode: 0o755, wantStage: true},
		{name: "group-readable jar staged", fileMode: 0o640, dirMode: 0o755, wantStage: true},
		{name: "private parent directory staged", fileMode: 0o644, dirMode: 0o700, wantStage: true},
		{name: "cross-UID readable jar reused", fileMode: 0o644, dirMode: 0o755, wantStage: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var base, jarPath string
			if tc.wantStage {
				var err error
				base, err = os.MkdirTemp("", "erya-tlc-jar-test-*")
				if err != nil {
					t.Fatalf("create temp base: %v", err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(base) })
				if err := os.Chmod(base, tc.dirMode); err != nil {
					t.Fatalf("set base dir mode: %v", err)
				}
				jarPath = filepath.Join(base, "tla2tools.jar")
				if err := os.WriteFile(jarPath, payload, 0o600); err != nil {
					t.Fatalf("write fixture jar: %v", err)
				}
				if err := os.Chmod(jarPath, tc.fileMode); err != nil {
					t.Fatalf("set fixture jar mode: %v", err)
				}
			} else {
				var ok bool
				base, jarPath, ok = newReusableJarFixture(t, payload, tc.fileMode)
				if !ok {
					t.Skip("no world-traversable temp root available for reuse fixture")
				}
				t.Cleanup(func() { _ = os.RemoveAll(base) })
				if !isContainerReadable(jarPath) {
					t.Fatalf("fixture %s should be container-readable (base %04o, jar %04o)", jarPath, tc.dirMode, tc.fileMode)
				}
			}

			stagedPath, cleanup, err := stageContainerJar(jarPath)
			if err != nil {
				t.Fatalf("stageContainerJar: %v", err)
			}
			if tc.wantStage == (stagedPath == jarPath) {
				t.Fatalf("stagedPath = %q, wantStage=%t, original=%q", stagedPath, tc.wantStage, jarPath)
			}
			got, err := os.ReadFile(stagedPath)
			if err != nil {
				t.Fatalf("read staged jar %s: %v", stagedPath, err)
			}
			if !bytes.Equal(got, payload) {
				t.Fatalf("staged jar content = %q, want %q", got, payload)
			}
			originalInfo, err := os.Stat(jarPath)
			if err != nil {
				t.Fatalf("stat original jar: %v", err)
			}
			if gotMode := originalInfo.Mode().Perm(); gotMode != tc.fileMode {
				t.Fatalf("original jar mode mutated to %04o, want %04o", gotMode, tc.fileMode)
			}
			if tc.wantStage {
				dir := filepath.Dir(stagedPath)
				dirInfo, err := os.Stat(dir)
				if err != nil {
					t.Fatalf("stat staged jar dir: %v", err)
				}
				if gotMode := dirInfo.Mode().Perm(); gotMode != 0o755 {
					t.Fatalf("staged jar dir mode = %04o, want 0755", gotMode)
				}
				fileInfo, err := os.Stat(stagedPath)
				if err != nil {
					t.Fatalf("stat staged jar: %v", err)
				}
				if gotMode := fileInfo.Mode().Perm(); gotMode != 0o644 {
					t.Fatalf("staged jar mode = %04o, want 0644", gotMode)
				}
				cleanup()
				if _, err := os.Stat(dir); !os.IsNotExist(err) {
					t.Fatalf("staged jar dir still exists after cleanup: stat err = %v", err)
				}
				if _, err := os.Stat(jarPath); err != nil {
					t.Fatalf("original jar removed by cleanup: %v", err)
				}
			} else {
				cleanup()
				if _, err := os.Stat(jarPath); err != nil {
					t.Fatalf("reused jar removed by cleanup: %v", err)
				}
			}
		})
	}
}

func newReusableJarFixture(t *testing.T, payload []byte, fileMode os.FileMode) (string, string, bool) {
	t.Helper()
	roots := []string{"/tmp", os.TempDir()}
	seen := map[string]bool{}
	for _, root := range roots {
		if root == "" || seen[root] {
			continue
		}
		seen[root] = true
		base, err := os.MkdirTemp(root, "erya-tlc-jar-reuse-*")
		if err != nil {
			continue
		}
		if err := os.Chmod(base, 0o755); err != nil {
			_ = os.RemoveAll(base)
			continue
		}
		jarPath := filepath.Join(base, "tla2tools.jar")
		if err := os.WriteFile(jarPath, payload, 0o600); err != nil {
			_ = os.RemoveAll(base)
			continue
		}
		if err := os.Chmod(jarPath, fileMode); err != nil {
			_ = os.RemoveAll(base)
			continue
		}
		if !isContainerReadable(jarPath) {
			_ = os.RemoveAll(base)
			continue
		}
		return base, jarPath, true
	}
	return "", "", false
}

func TestStageContainerSpec_StagesOnlyModelAndConfigWithReadableModes(t *testing.T) {
	callerDir := filepath.Join(t.TempDir(), "private-spec")
	if err := os.MkdirAll(callerDir, 0o750); err != nil {
		t.Fatalf("prepare caller spec dir: %v", err)
	}
	if err := os.Chmod(callerDir, 0o700); err != nil {
		t.Fatalf("tighten caller spec dir: %v", err)
	}
	model := []byte("---- MODULE WorkerTicket ----\n====\n")
	cfg := []byte("SPECIFICATION Spec\n")
	for name, data := range map[string][]byte{"WorkerTicket.tla": model, "WorkerTicket.cfg": cfg} {
		path := filepath.Join(callerDir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatalf("write caller %s: %v", name, err)
		}
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatalf("tighten caller %s: %v", name, err)
		}
	}
	unrelated := filepath.Join(callerDir, "secret.txt")
	if err := os.WriteFile(unrelated, []byte("not for container"), 0o600); err != nil {
		t.Fatalf("write unrelated file: %v", err)
	}
	if err := os.Chmod(unrelated, 0o600); err != nil {
		t.Fatalf("tighten unrelated file: %v", err)
	}

	stagedDir, cleanup, err := stageContainerSpec(callerDir, "WorkerTicket")
	if err != nil {
		t.Fatalf("stageContainerSpec: %v", err)
	}
	if stagedDir == callerDir {
		t.Fatal("container spec staging must use a dedicated directory, not the caller output dir")
	}
	entries, err := os.ReadDir(stagedDir)
	if err != nil {
		t.Fatalf("read staged spec dir: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("staged spec dir entries = %v, want only model and config", entries)
	}
	for name, want := range map[string][]byte{"WorkerTicket.tla": model, "WorkerTicket.cfg": cfg} {
		got, err := os.ReadFile(filepath.Join(stagedDir, name))
		if err != nil {
			t.Fatalf("read staged %s: %v", name, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("staged %s = %q, want %q", name, got, want)
		}
		if runtime.GOOS != "windows" {
			info, err := os.Stat(filepath.Join(stagedDir, name))
			if err != nil {
				t.Fatalf("stat staged %s: %v", name, err)
			}
			if gotMode := info.Mode().Perm(); gotMode != 0o644 {
				t.Fatalf("staged %s mode = %04o, want 0644", name, gotMode)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(stagedDir, "secret.txt")); !os.IsNotExist(err) {
		t.Fatalf("unrelated caller file must not be staged: stat err = %v", err)
	}
	if runtime.GOOS != "windows" {
		dirInfo, err := os.Stat(stagedDir)
		if err != nil {
			t.Fatalf("stat staged spec dir: %v", err)
		}
		if gotMode := dirInfo.Mode().Perm(); gotMode != 0o755 {
			t.Fatalf("staged spec dir mode = %04o, want 0755", gotMode)
		}
		callerInfo, err := os.Stat(callerDir)
		if err != nil {
			t.Fatalf("stat caller spec dir: %v", err)
		}
		if gotMode := callerInfo.Mode().Perm(); gotMode != 0o700 {
			t.Fatalf("caller spec dir mode mutated to %04o, want 0700", gotMode)
		}
	}
	cleanup()
	if _, err := os.Stat(stagedDir); !os.IsNotExist(err) {
		t.Fatalf("staged spec dir still exists after cleanup: stat err = %v", err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("caller dir contents removed by cleanup: %v", err)
	}
}
