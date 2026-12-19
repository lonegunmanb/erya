package hookspurity_test

import (
	"testing"

	"github.com/lonegunmanb/erya/tools/hookspurity"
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
