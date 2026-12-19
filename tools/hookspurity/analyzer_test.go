package hookspurity_test

import (
	"go/build"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/tools/hookspurity"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
)

func TestHooksPurity_ValidInternalDomain(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), hookspurity.Analyzer, "erya/internal/domain")
}

func TestHooksPurity_ActorDomainAllFiveViolations(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), hookspurity.Analyzer, "erya/internal/actor/sample/domain")
}

func TestHooksPurity_SkipsNonDomainPackages(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), hookspurity.Analyzer, "erya/internal/other")
}

func TestHooksPurity_OverlayRegressions_ErrorsNewDotImportAndAlias(t *testing.T) {
	t.Parallel()
	runOverlay(t, map[string]string{
		"erya/internal/domain/errors_dot.go": `package domain

import . "errors"

var ErrDot = New("dot")
var ErrDotNonLiteral = New("dynamic" + "text") // want "\\[HP003\\]"
var Mutable = map[string]int{}                 // want "\\[HP003\\]"
`,
		"erya/internal/domain/errors_alias.go": `package domain

import errs "errors"

var ErrAlias = errs.New("alias")
var ErrAliasNonLiteral = errs.New("x" + "y") // want "\\[HP003\\]"
`,
	}, "erya/internal/domain")
}

func TestHooksPurity_OverlayRegressions_HP005TypeTraversal(t *testing.T) {
	t.Parallel()
	runOverlay(t, map[string]string{
		"erya/internal/helper/helper.go": `package helper

type Imported struct {
	Items map[string]int
}

type Box[T any] struct {
	Values []T
}

type Alias = Imported
`,
		"erya/internal/domain/services.go": `package domain

import (
	"log/slog"

	"erya/internal/helper"
)

type scalarNested struct {
	Name  string
	Count int
}

type scalarService struct {
	Label  string
	Count  int
	Log    *slog.Logger
	Nested scalarNested
}

func (s *scalarService) Describe() string { return s.Label }

type aliasInner struct {
	ptr *int // want "\\[HP005\\]"
}

type aliasInnerAlias = aliasInner

type aliasService struct {
	inner aliasInnerAlias
}

func (s *aliasService) Touch() {}

type derivedInner struct {
	slots []string // want "\\[HP005\\]"
}

type underlyingBase derivedInner

type underlyingService struct {
	base underlyingBase
}

func (s *underlyingService) Touch() {}

type genericBox[T any] struct {
	data map[string]T // want "\\[HP005\\]"
}

type substitutedBox[T any] struct {
	value T // want "\\[HP005\\]"
}

type genericService struct {
	box  genericBox[string]
	slot substitutedBox[[]byte]
}

func (s *genericService) Touch() {}

type importedService struct {
	imported helper.Imported    // want "\\[HP005\\]"
	box      helper.Box[string] // want "\\[HP005\\]"
	alias    helper.Alias       // want "\\[HP005\\]"
}

func (s *importedService) Touch() {}
`,
	}, "erya/internal/domain")
}

func TestHooksPurity_OverlayRegressions_ReceiverObjectsAndAlias(t *testing.T) {
	t.Parallel()
	runOverlay(t, map[string]string{
		"erya/internal/domain/receivers.go": `package domain

type shadowService struct {
	count int
}

type shadowAlias = shadowService

func (s *shadowService) ShadowedParam() {
	func(s *shadowService) {
		s.count++
		s.count = 3
	}(nil)
}

func (s *shadowService) ShadowedBlock() {
	{
		s := &shadowService{}
		s.count++
		s = &shadowService{}
	}
}

func (s *shadowService) Mutate() {
	s.count++   // want "\\[HP005\\]"
	s.count = 1 // want "\\[HP005\\]"
}

func (a *shadowAlias) AliasMutate() {
	a.count++ // want "\\[HP005\\]"
}
`,
	}, "erya/internal/domain")
}

func TestHooksPurity_OverlayRegressions_TargetPackageScope(t *testing.T) {
	t.Parallel()
	runOverlay(t, map[string]string{
		"erya/internal/domain/realmain/main.go": `package main
var state int // want "\\[HP003\\]"
func main() {}`,
		"erya/internal/domain/real.test/main.go": `package main
var state int // want "\\[HP003\\]"
func main() {}`,
		"erya/internal/domain/name.test/state.go": `package domain
var state int // want "\\[HP003\\]"
`,
	}, "erya/internal/domain/realmain", "erya/internal/domain/real.test", "erya/internal/domain/name.test")
}

func TestHooksPurity_OverlayRegressions_PointerReceiverAlias(t *testing.T) {
	t.Parallel()
	runOverlay(t, map[string]string{
		"erya/internal/domain/ptralias/domain.go": `package domain
type Service struct {
	data  []int // want "\\[HP005\\]"
	count int
}
type ServicePtr = *Service
func (s ServicePtr) Bump() {
	s.count++ // want "\\[HP005\\]"
}`,
	}, "erya/internal/domain/ptralias")
}

func TestHooksPurity_OverlayRegressions_NonStructPointerReceivers(t *testing.T) {
	t.Parallel()
	runOverlay(t, map[string]string{
		"erya/internal/domain/named/domain.go": `package domain
type Seq []int
func (p *Seq) Len() int { return len(*p) }
type Dict map[string]int
func (p *Dict) Len() int { return len(*p) }`,
	}, "erya/internal/domain/named")
}

func TestHooksPurity_OverlayRegressions_LoggerExemptionExact(t *testing.T) {
	t.Parallel()
	runOverlay(t, map[string]string{
		"erya/internal/domain/logger/domain.go": `package domain
import "log/slog"
type ExactAlias = *slog.Logger
type DistinctPointer *slog.Logger
type Service struct {
	Allowed     *slog.Logger
	Alias       ExactAlias
	Distinct    DistinctPointer // want "\\[HP005\\]"
	LoggerValue slog.Logger     // want "\\[HP005\\]"
}
func (*Service) Read() int { return 1 }`,
	}, "erya/internal/domain/logger")
}

func TestHooksPurity_OverlayRegressions_ImportedPrivateMutableField(t *testing.T) {
	t.Parallel()
	runOverlay(t, map[string]string{
		"erya/internal/helper/helper.go": `package helper
type Mutable struct { items []int }
func (v Mutable) ChangeFirst() { if len(v.items) != 0 { v.items[0]++ } }
type Scalar struct { label string }`,
		"erya/internal/domain/imported/domain.go": `package domain
import "erya/internal/helper"
type Service struct {
	Wrapped helper.Mutable // want "\\[HP005\\]"
	Scalar  helper.Scalar
}
func (*Service) Read() int { return 1 }`,
	}, "erya/internal/domain/imported")
}

func TestHooksPurity_OverlayRegressions_SkipsTestFilesAndSyntheticTestMain(t *testing.T) {
	t.Parallel()
	runOverlay(t, map[string]string{
		"erya/internal/domain/sub/base.go": `package sub

func Value() int { return 1 }
`,
		"erya/internal/domain/sub/base_test.go": `package sub

import (
	"sync"
	"testing"
	"time"
)

var mu sync.Mutex

func TestValue(t *testing.T) {
	if Value() != 1 {
		t.Fatal(time.Now())
	}
	mu.Lock()
}
`,
	}, "erya/internal/domain/sub")
}

func TestHooksPurity_OverlayRegressions_QC007(t *testing.T) {
	t.Parallel()
	t.Run("ProductionMainWithCommentInBody", func(t *testing.T) {
		t.Parallel()
		runOverlay(t, map[string]string{
			"erya/internal/domain/commentbody/main.go": `package main
var state int // want "\\[HP003\\].*state"
func main() {
	// Code generated by 'go test'. This tool prints that banner.
}`,
		}, "erya/internal/domain/commentbody")
	})
	t.Run("ProductionDotTestMainWithBanner", func(t *testing.T) {
		t.Parallel()
		runOverlay(t, map[string]string{
			"erya/internal/domain/commentheader.test/main.go": `// Code generated by 'go test'. DO NOT EDIT.
package main
var state int // want "\\[HP003\\].*state"
func main() {}`,
		}, "erya/internal/domain/commentheader.test")
	})
	t.Run("SyntheticTestMainControl", func(t *testing.T) {
		t.Parallel()
		results := runOverlay(t, map[string]string{
			"erya/internal/domain/sub/base.go": `package sub
var productionState int // want "\\[HP003\\].*productionState"
`,
			"erya/internal/domain/sub/base_test.go": `package sub
import "testing"
var testState int
func TestValue(*testing.T) {}`,
		}, "erya/internal/domain/sub")
		foundSynthetic := false
		for _, result := range results {
			if result.Pass == nil || result.Pass.Pkg == nil {
				continue
			}
			if result.Pass.Pkg.Path() != "erya/internal/domain/sub.test" {
				continue
			}
			foundSynthetic = true
			if result.Pass.Pkg.Name() != "main" {
				t.Fatalf("synthetic test main package name = %q, want main", result.Pass.Pkg.Name())
			}
			if len(result.Diagnostics) != 0 {
				t.Fatalf("synthetic test main diagnostics = %v, want none", result.Diagnostics)
			}
		}
		if !foundSynthetic {
			t.Fatalf("loaded synthetic test main erya/internal/domain/sub.test was not analyzed")
		}
	})
}

func TestHooksPurity_OverlayRegressions_QC008(t *testing.T) {
	t.Parallel()
	const cgoSource = `package main
/* static int value(void) { return 1; } */
import "C"
var productionState int // want "\\[HP003\\].*productionState"
func main() { productionState = int(C.value()) }
`
	type wantDiagnostic struct {
		file          string
		line          int
		messageSubstr string
	}
	cases := []struct {
		name                 string
		files                map[string]string
		pattern              string
		wantPkgPath          string
		wantPkgName          string
		wantHP003            []wantDiagnostic
		syntheticPkg         string
		requireCgo           bool
		ignoreCgoBoilerplate bool
	}{
		{
			name:        "ProductionDotTestCgoMain",
			files:       map[string]string{"erya/internal/domain/cgo_main.test/main.go": cgoSource},
			pattern:     "erya/internal/domain/cgo_main.test",
			wantPkgPath: "erya/internal/domain/cgo_main.test",
			wantPkgName: "main",
			wantHP003: []wantDiagnostic{
				{file: "main.go", line: 4, messageSubstr: `mutable variable "productionState"`},
			},
			requireCgo:           true,
			ignoreCgoBoilerplate: true,
		},
		{
			name:        "ProductionCgoMainControl",
			files:       map[string]string{"erya/internal/domain/cgo_main/main.go": cgoSource},
			pattern:     "erya/internal/domain/cgo_main",
			wantPkgPath: "erya/internal/domain/cgo_main",
			wantPkgName: "main",
			wantHP003: []wantDiagnostic{
				{file: "main.go", line: 4, messageSubstr: `mutable variable "productionState"`},
			},
			requireCgo:           true,
			ignoreCgoBoilerplate: true,
		},
		{
			name: "ProductionMainWithCommentInBody",
			files: map[string]string{"erya/internal/domain/commentbody/main.go": `package main
var state int // want "\\[HP003\\].*state"
func main() {
	// Code generated by 'go test'. This tool prints that banner.
}`},
			pattern:     "erya/internal/domain/commentbody",
			wantPkgPath: "erya/internal/domain/commentbody",
			wantPkgName: "main",
			wantHP003: []wantDiagnostic{
				{file: "main.go", line: 2, messageSubstr: `mutable variable "state"`},
			},
		},
		{
			name: "ProductionDotTestMainWithBanner",
			files: map[string]string{"erya/internal/domain/commentheader.test/main.go": `// Code generated by 'go test'. DO NOT EDIT.
package main
var state int // want "\\[HP003\\].*state"
func main() {}`},
			pattern:     "erya/internal/domain/commentheader.test",
			wantPkgPath: "erya/internal/domain/commentheader.test",
			wantPkgName: "main",
			wantHP003: []wantDiagnostic{
				{file: "main.go", line: 3, messageSubstr: `mutable variable "state"`},
			},
		},
		{
			name: "SyntheticTestMainControl",
			files: map[string]string{
				"erya/internal/domain/sub/base.go": `package sub
var productionState int // want "\\[HP003\\].*productionState"
`,
				"erya/internal/domain/sub/base_test.go": `package sub
import "testing"
var testState int
func TestValue(*testing.T) {}`,
			},
			pattern:     "erya/internal/domain/sub",
			wantPkgPath: "erya/internal/domain/sub",
			wantPkgName: "sub",
			wantHP003: []wantDiagnostic{
				{file: "base.go", line: 2, messageSubstr: `mutable variable "productionState"`},
			},
			syntheticPkg: "erya/internal/domain/sub.test",
		},
	}
	for _, tt := range cases {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if tt.requireCgo && !cgoTestAvailable() {
				t.Skip("cgo or a C compiler is unavailable")
			}
			analyzer := hookspurity.Analyzer
			if tt.ignoreCgoBoilerplate {
				analyzer = filteredOverlayAnalyzer(func(pass *analysis.Pass, diag analysis.Diagnostic) bool {
					if !strings.Contains(diag.Message, `mutable variable "productionState"`) {
						return false
					}
					return filepath.Base(pass.Fset.Position(diag.Pos).Filename) == "main.go"
				})
			}
			results := runOverlayWithAnalyzer(t, analyzer, tt.files, tt.pattern)
			byPath := make(map[string]*analysistest.Result, len(results))
			for _, result := range results {
				if result.Pass == nil || result.Pass.Pkg == nil {
					continue
				}
				byPath[result.Pass.Pkg.Path()] = result
			}
			result, ok := byPath[tt.wantPkgPath]
			if !ok {
				t.Fatalf("result for %q not found in %v", tt.wantPkgPath, byPath)
			}
			if result.Pass.Pkg.Name() != tt.wantPkgName {
				t.Fatalf("package %q name = %q, want %q", tt.wantPkgPath, result.Pass.Pkg.Name(), tt.wantPkgName)
			}
			var got []wantDiagnostic
			for _, diag := range result.Diagnostics {
				if !strings.Contains(diag.Message, "[HP003]") {
					continue
				}
				pos := result.Pass.Fset.Position(diag.Pos)
				got = append(got, wantDiagnostic{
					file:          filepath.Base(pos.Filename),
					line:          pos.Line,
					messageSubstr: diag.Message,
				})
			}
			if len(got) != len(tt.wantHP003) {
				t.Fatalf("HP003 diagnostics = %v, want %v", got, tt.wantHP003)
			}
			for i := range got {
				want := tt.wantHP003[i]
				if got[i].file != want.file || got[i].line != want.line || !strings.Contains(got[i].messageSubstr, want.messageSubstr) {
					t.Fatalf("HP003 diagnostic[%d] = %v, want file=%q line=%d message containing %q", i, got[i], want.file, want.line, want.messageSubstr)
				}
			}
			if tt.syntheticPkg != "" {
				synthetic, ok := byPath[tt.syntheticPkg]
				if !ok {
					t.Fatalf("synthetic package %q not found in %v", tt.syntheticPkg, byPath)
				}
				if synthetic.Pass.Pkg.Name() != "main" {
					t.Fatalf("synthetic package %q name = %q, want main", tt.syntheticPkg, synthetic.Pass.Pkg.Name())
				}
				if len(synthetic.Diagnostics) != 0 {
					t.Fatalf("synthetic package %q diagnostics = %v, want none", tt.syntheticPkg, synthetic.Diagnostics)
				}
			}
		})
	}
}

func cgoTestAvailable() bool {
	if !build.Default.CgoEnabled {
		return false
	}
	for _, candidate := range []string{os.Getenv("CC"), "gcc", "cc", "clang"} {
		if candidate == "" {
			continue
		}
		if _, err := exec.LookPath(candidate); err == nil {
			return true
		}
	}
	return false
}

func runOverlay(t *testing.T, files map[string]string, patterns ...string) []*analysistest.Result {
	t.Helper()
	return runOverlayWithAnalyzer(t, hookspurity.Analyzer, files, patterns...)
}

func runOverlayWithAnalyzer(t *testing.T, analyzer *analysis.Analyzer, files map[string]string, patterns ...string) []*analysistest.Result {
	t.Helper()
	dir, cleanup, err := analysistest.WriteFiles(files)
	if err != nil {
		t.Fatalf("WriteFiles() error = %v", err)
	}
	t.Cleanup(cleanup)
	return analysistest.Run(t, dir, analyzer, patterns...)
}

func filteredOverlayAnalyzer(keep func(*analysis.Pass, analysis.Diagnostic) bool) *analysis.Analyzer {
	base := *hookspurity.Analyzer
	originalRun := hookspurity.Analyzer.Run
	base.Run = func(pass *analysis.Pass) (any, error) {
		filtered := *pass
		filtered.Report = func(diag analysis.Diagnostic) {
			if keep(pass, diag) {
				pass.Report(diag)
			}
		}
		return originalRun(&filtered)
	}
	return &base
}

func TestHooksPurity_ImportPathClassifier(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		path      string
		wantRule  string
		wantParam string
		wantBan   bool
	}{
		{name: "sync", path: "sync", wantRule: "HP001", wantParam: `import "sync"`, wantBan: true},
		{name: "sync/atomic", path: "sync/atomic", wantRule: "HP001", wantParam: `import "sync/atomic"`, wantBan: true},
		{name: "x/sync", path: "golang.org/x/sync", wantRule: "HP001", wantParam: `import "golang.org/x/sync"`, wantBan: true},
		{name: "x/sync/sub", path: "golang.org/x/sync/errgroup", wantRule: "HP001", wantParam: `import "golang.org/x/sync/errgroup"`, wantBan: true},
		{name: "context", path: "context", wantRule: "HP002", wantParam: "context", wantBan: true},
		{name: "os", path: "os", wantRule: "HP002", wantParam: "os", wantBan: true},
		{name: "os/exec", path: "os/exec", wantRule: "HP002", wantParam: "os/exec", wantBan: true},
		{name: "syscall", path: "syscall", wantRule: "HP002", wantParam: "syscall", wantBan: true},
		{name: "unsafe", path: "unsafe", wantRule: "HP002", wantParam: "unsafe", wantBan: true},
		{name: "reflect", path: "reflect", wantRule: "HP002", wantParam: "reflect", wantBan: true},
		{name: "net", path: "net", wantRule: "HP002", wantParam: "net", wantBan: true},
		{name: "net/http", path: "net/http", wantRule: "HP002", wantParam: "net/http", wantBan: true},
		{name: "io/ioutil", path: "io/ioutil", wantRule: "HP002", wantParam: "io/ioutil", wantBan: true},
		{name: "io/fs", path: "io/fs", wantRule: "HP002", wantParam: "io/fs", wantBan: true},
		{name: "database/sql", path: "database/sql", wantRule: "HP002", wantParam: "database/sql", wantBan: true},
		{name: "database/prefix", path: "database/driver", wantRule: "HP002", wantParam: "database/driver", wantBan: true},
		{name: "plugin", path: "plugin", wantRule: "HP002", wantParam: "plugin", wantBan: true},
		{name: "runtime", path: "runtime", wantRule: "HP002", wantParam: "runtime", wantBan: true},
		{name: "runtime/prefix", path: "runtime/debug", wantRule: "HP002", wantParam: "runtime/debug", wantBan: true},
		{name: "hash/maphash", path: "hash/maphash", wantRule: "HP002", wantParam: "hash/maphash", wantBan: true},
		{name: "log", path: "log", wantRule: "HP002", wantParam: "log", wantBan: true},
		{name: "path/filepath", path: "path/filepath", wantRule: "HP002", wantParam: "path/filepath", wantBan: true},
		{name: "dapr prefix", path: "github.com/dapr/go-sdk/client", wantRule: "HP002", wantParam: "github.com/dapr/go-sdk/client", wantBan: true},
		{name: "actorrt suffix", path: "github.com/lonegunmanb/erya/internal/actorrt", wantRule: "HP002", wantParam: "github.com/lonegunmanb/erya/internal/actorrt", wantBan: true},
		{name: "daprhost suffix", path: "github.com/lonegunmanb/erya/internal/daprhost", wantRule: "HP002", wantParam: "github.com/lonegunmanb/erya/internal/daprhost", wantBan: true},
		{name: "relay suffix", path: "github.com/lonegunmanb/erya/internal/relay", wantRule: "HP002", wantParam: "github.com/lonegunmanb/erya/internal/relay", wantBan: true},
		{name: "log/slog allowed", path: "log/slog", wantBan: false},
		{name: "net/url allowed", path: "net/url", wantBan: false},
		{name: "net/netip allowed", path: "net/netip", wantBan: false},
		{name: "errors allowed", path: "errors", wantBan: false},
		{name: "time allowed", path: "time", wantBan: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rule, param, banned := hookspurity.ClassifyImportViolation(tc.path)
			if banned != tc.wantBan {
				t.Fatalf("ClassifyImportViolation(%q) banned=%v want %v", tc.path, banned, tc.wantBan)
			}
			if rule != tc.wantRule {
				t.Fatalf("ClassifyImportViolation(%q) rule=%q want %q", tc.path, rule, tc.wantRule)
			}
			if param != tc.wantParam {
				t.Fatalf("ClassifyImportViolation(%q) param=%q want %q", tc.path, param, tc.wantParam)
			}
		})
	}
}
