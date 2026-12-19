// Package hookspurity implements the erya domain purity analyzer.
package hookspurity

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
)

const (
	msgHP001 = "[HP001] concurrency primitive (%s) is forbidden in domain logic | FIX: keep domain calculation single-threaded; declare async coordination via Outcome branches and s.Emit in contracts/actors/*_spec.go."
	msgHP002 = "[HP002] forbidden I/O or runtime SDK import %q in domain package | FIX: strip direct Dapr/network/OS calls; return updated Domain state and Outcome enum so generated actor code executes persistence and messaging."
	msgHP003 = "[HP003] package-level mutable variable %q creates unpersisted shadow state | FIX: move persistent business data into the Domain state struct, or declare static constants as const."
	msgHP004 = "[HP004] non-deterministic call %s.%s breaks state-machine replayability | FIX: pass logical timestamps or epochs via request parameters rather than reading wall-clock time or random generators."
	msgHP005 = "[HP005] mutating or holding mutable receiver field %q in domain service creates unpersisted state lost on Actor deactivation | FIX: keep service receiver fields strictly read-only scalars (or *slog.Logger); store all mutable maps/slices/pointers in the Domain state struct."
)

// Analyzer enforces HP001-HP005 domain purity rules on erya domain packages.
var Analyzer = &analysis.Analyzer{
	Name: "hookspurity",
	Doc:  "checks that erya domain packages remain deterministic and free of concurrency, I/O, mutable globals, and mutable service state",
	Run:  run,
}

func isTargetDomainPkg(pkg *types.Package) bool {
	if pkg == nil || strings.HasSuffix(pkg.Name(), "_test") {
		return false
	}
	p := filepath.ToSlash(pkg.Path())
	if p == "internal/domain" || strings.HasSuffix(p, "/internal/domain") || strings.Contains(p, "/internal/domain/") {
		return true
	}
	return strings.Contains(p, "/internal/actor/") && strings.HasSuffix(p, "/domain")
}

// ClassifyImportViolation classifies an import path against HP001/HP002.
// It returns the rule ID, the formatted parameter for the diagnostic template,
// and whether the import is forbidden.
func ClassifyImportViolation(path string) (rule, detail string, forbidden bool) {
	switch path {
	case "sync", "sync/atomic":
		return "HP001", fmt.Sprintf("import %q", path), true
	case "golang.org/x/sync":
		return "HP001", fmt.Sprintf("import %q", path), true
	}
	if strings.HasPrefix(path, "golang.org/x/sync/") {
		return "HP001", fmt.Sprintf("import %q", path), true
	}

	switch path {
	case "context", "os", "syscall", "unsafe", "reflect", "net", "io/ioutil",
		"database/sql", "plugin", "runtime", "hash/maphash", "log":
		return "HP002", path, true
	}
	if path == "log/slog" || path == "net/url" || path == "net/netip" {
		return "", "", false
	}
	for _, prefix := range []string{
		"github.com/dapr/", "os/", "runtime/", "io/fs", "path/filepath", "database/", "net/",
	} {
		if strings.HasPrefix(path, prefix) {
			return "HP002", path, true
		}
	}
	for _, suffix := range []string{"/internal/actorrt", "/internal/daprhost", "/internal/relay"} {
		if strings.HasSuffix(path, suffix) {
			return "HP002", path, true
		}
	}
	return "", "", false
}

func run(pass *analysis.Pass) (any, error) {
	if !isTargetDomainPkg(pass.Pkg) {
		return nil, nil
	}
	files := make([]*ast.File, 0, len(pass.Files))
	for _, file := range pass.Files {
		if isTestFile(pass, file) {
			continue
		}
		files = append(files, file)
		checkFile(pass, file)
	}
	checkServiceStructs(pass, files)
	return nil, nil
}

func isTestFile(pass *analysis.Pass, file *ast.File) bool {
	tokenFile := pass.Fset.File(file.Pos())
	if tokenFile == nil {
		return false
	}
	return strings.HasSuffix(filepath.ToSlash(tokenFile.Name()), "_test.go")
}

func checkFile(pass *analysis.Pass, file *ast.File) {
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		rule, detail, forbidden := ClassifyImportViolation(path)
		if !forbidden {
			continue
		}
		if rule == "HP001" {
			report(pass, imp.Path.Pos(), fmt.Sprintf(msgHP001, detail))
		} else {
			report(pass, imp.Path.Pos(), fmt.Sprintf(msgHP002, detail))
		}
	}

	for _, decl := range file.Decls {
		checkVarDecl(pass, decl)
	}
	ast.Inspect(file, func(node ast.Node) bool {
		checkASTNode(pass, node)
		return true
	})
}

func checkVarDecl(pass *analysis.Pass, decl ast.Decl) {
	gen, ok := decl.(*ast.GenDecl)
	if !ok || gen.Tok != token.VAR {
		return
	}
	for _, spec := range gen.Specs {
		valueSpec, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		if len(valueSpec.Names) == 1 && isErrorsNewSentinel(pass, valueSpec) {
			continue
		}
		for _, name := range valueSpec.Names {
			if name.Name == "_" {
				continue
			}
			report(pass, name.Pos(), fmt.Sprintf(msgHP003, name.Name))
		}
	}
}

func isErrorsNewSentinel(pass *analysis.Pass, spec *ast.ValueSpec) bool {
	if len(spec.Values) != 1 {
		return false
	}
	call, ok := ast.Unparen(spec.Values[0]).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "errors" || fn.Name() != "New" {
		return false
	}
	lit, ok := ast.Unparen(call.Args[0]).(*ast.BasicLit)
	return ok && lit.Kind == token.STRING
}

func checkASTNode(pass *analysis.Pass, node ast.Node) {
	switch n := node.(type) {
	case *ast.GoStmt:
		report(pass, n.Pos(), fmt.Sprintf(msgHP001, "goroutine (go statement)"))
	case *ast.ChanType:
		report(pass, n.Pos(), fmt.Sprintf(msgHP001, "channel type"))
	case *ast.SendStmt:
		report(pass, n.Pos(), fmt.Sprintf(msgHP001, "channel send"))
	case *ast.UnaryExpr:
		if n.Op == token.ARROW {
			report(pass, n.Pos(), fmt.Sprintf(msgHP001, "channel receive"))
		}
	case *ast.CallExpr:
		checkNonDeterministicCall(pass, n)
	}
}

func checkNonDeterministicCall(pass *analysis.Pass, call *ast.CallExpr) {
	id, fn := resolvedCallFunc(pass, call)
	if fn == nil || fn.Pkg() == nil {
		return
	}
	switch fn.Pkg().Path() {
	case "time":
		if timeForbiddenCalls[fn.Name()] {
			report(pass, id.Pos(), fmt.Sprintf(msgHP004, "time", fn.Name()))
		}
	case "math/rand", "math/rand/v2", "crypto/rand":
		report(pass, id.Pos(), fmt.Sprintf(msgHP004, fn.Pkg().Path(), fn.Name()))
	}
}

var timeForbiddenCalls = map[string]bool{
	"Now": true, "Since": true, "Until": true, "Sleep": true, "After": true,
	"Tick": true, "NewTimer": true, "NewTicker": true, "AfterFunc": true,
}

func resolvedCallFunc(pass *analysis.Pass, call *ast.CallExpr) (*ast.Ident, *types.Func) {
	fun := ast.Unparen(call.Fun)
	switch f := fun.(type) {
	case *ast.IndexExpr:
		fun = ast.Unparen(f.X)
	case *ast.IndexListExpr:
		fun = ast.Unparen(f.X)
	}
	var id *ast.Ident
	switch f := fun.(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	default:
		return nil, nil
	}
	fn, _ := pass.TypesInfo.Uses[id].(*types.Func)
	return id, fn
}

func report(pass *analysis.Pass, pos token.Pos, message string) {
	pass.Report(analysis.Diagnostic{Pos: pos, Message: message})
}

type pointerMethod struct {
	decl *ast.FuncDecl
	recv string
}

func checkServiceStructs(pass *analysis.Pass, files []*ast.File) {
	localStructs := make(map[string]*ast.StructType)
	services := make(map[string]bool)
	var methods []pointerMethod

	for _, file := range files {
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				collectStructDecl(d, localStructs)
			case *ast.FuncDecl:
				if m, ok := classifyPointerMethod(pass, d, services); ok {
					methods = append(methods, m)
				}
			}
		}
	}

	serviceNames := make([]string, 0, len(services))
	for name := range services {
		serviceNames = append(serviceNames, name)
	}
	sort.Strings(serviceNames)

	visited := make(map[string]bool)
	reported := make(map[token.Pos]bool)
	for _, name := range serviceNames {
		st, ok := localStructs[name]
		if !ok || visited[name] {
			continue
		}
		visited[name] = true
		checkStructFields(pass, st, localStructs, visited, reported)
	}
	for _, method := range methods {
		checkMethodMutations(pass, method.decl, method.recv)
	}
}

func collectStructDecl(decl *ast.GenDecl, localStructs map[string]*ast.StructType) {
	if decl.Tok != token.TYPE {
		return
	}
	for _, spec := range decl.Specs {
		ts, ok := spec.(*ast.TypeSpec)
		if !ok {
			continue
		}
		if st, ok := ts.Type.(*ast.StructType); ok {
			localStructs[ts.Name.Name] = st
		}
	}
}

func classifyPointerMethod(pass *analysis.Pass, decl *ast.FuncDecl, services map[string]bool) (pointerMethod, bool) {
	if decl.Recv == nil || len(decl.Recv.List) == 0 {
		return pointerMethod{}, false
	}
	recvField := decl.Recv.List[0]
	typ := pass.TypesInfo.TypeOf(recvField.Type)
	ptr, isPtr := typ.(*types.Pointer)
	if !isPtr {
		return pointerMethod{}, false
	}
	typ = types.Unalias(ptr.Elem())
	if named, ok := typ.(*types.Named); ok && named.Obj() != nil && named.Obj().Pkg() == pass.Pkg {
		services[named.Obj().Name()] = true
	}
	recv := ""
	if len(recvField.Names) > 0 {
		recv = recvField.Names[0].Name
	}
	return pointerMethod{decl: decl, recv: recv}, true
}

func checkStructFields(pass *analysis.Pass, st *ast.StructType, localStructs map[string]*ast.StructType, visited map[string]bool, reported map[token.Pos]bool) {
	if st == nil || st.Fields == nil {
		return
	}
	for _, field := range st.Fields.List {
		if len(field.Names) == 0 {
			checkFieldType(pass, field.Type, embeddedFieldName(field.Type), field.Pos(), localStructs, visited, reported)
			continue
		}
		for _, name := range field.Names {
			checkFieldType(pass, field.Type, name.Name, name.Pos(), localStructs, visited, reported)
		}
	}
}

func embeddedFieldName(expr ast.Expr) string {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	case *ast.StarExpr:
		return embeddedFieldName(e.X)
	default:
		return ""
	}
}

func checkFieldType(pass *analysis.Pass, expr ast.Expr, fieldName string, pos token.Pos, localStructs map[string]*ast.StructType, visited map[string]bool, reported map[token.Pos]bool) {
	if st, ok := ast.Unparen(expr).(*ast.StructType); ok {
		checkStructFields(pass, st, localStructs, visited, reported)
		return
	}
	typ := pass.TypesInfo.TypeOf(expr)
	if typ == nil {
		return
	}
	checkForbiddenFieldType(pass, typ, fieldName, pos, localStructs, visited, reported)
}

func checkForbiddenFieldType(pass *analysis.Pass, typ types.Type, fieldName string, pos token.Pos, localStructs map[string]*ast.StructType, visited map[string]bool, reported map[token.Pos]bool) {
	typ = types.Unalias(typ)
	if ptr, ok := typ.(*types.Pointer); ok {
		if isSlogLoggerPointer(ptr) {
			return
		}
		reportField(pass, reported, pos, fieldName)
		return
	}
	if named, ok := typ.(*types.Named); ok {
		if named.Obj() != nil && named.Obj().Pkg() == pass.Pkg {
			if st, found := localStructs[named.Obj().Name()]; found {
				if !visited[named.Obj().Name()] {
					visited[named.Obj().Name()] = true
					checkStructFields(pass, st, localStructs, visited, reported)
				}
				return
			}
		}
		typ = named.Underlying()
		if _, isStruct := typ.(*types.Struct); isStruct {
			return
		}
	}
	switch u := typ.(type) {
	case *types.Map, *types.Slice, *types.Chan, *types.Signature, *types.Interface:
		reportField(pass, reported, pos, fieldName)
	case *types.Pointer:
		if !isSlogLoggerPointer(u) {
			reportField(pass, reported, pos, fieldName)
		}
	case *types.Array:
		checkForbiddenFieldType(pass, u.Elem(), fieldName, pos, localStructs, visited, reported)
	}
}

func isSlogLoggerPointer(ptr *types.Pointer) bool {
	named, ok := types.Unalias(ptr.Elem()).(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Pkg().Path() == "log/slog" && named.Obj().Name() == "Logger"
}

func reportField(pass *analysis.Pass, reported map[token.Pos]bool, pos token.Pos, fieldName string) {
	if reported[pos] {
		return
	}
	reported[pos] = true
	report(pass, pos, fmt.Sprintf(msgHP005, fieldName))
}

func checkMethodMutations(pass *analysis.Pass, decl *ast.FuncDecl, recv string) {
	if decl.Body == nil || recv == "" || recv == "_" {
		return
	}
	ast.Inspect(decl.Body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				checkMutatedReceiverExpr(pass, lhs, recv)
			}
		case *ast.IncDecStmt:
			checkMutatedReceiverExpr(pass, n.X, recv)
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				if field, ok := receiverField(n.X, recv); ok {
					report(pass, n.Pos(), fmt.Sprintf(msgHP005, field))
				}
			}
		}
		return true
	})
}

func checkMutatedReceiverExpr(pass *analysis.Pass, expr ast.Expr, recv string) {
	if field, ok := receiverField(expr, recv); ok {
		report(pass, expr.Pos(), fmt.Sprintf(msgHP005, field))
	}
}

func receiverField(expr ast.Expr, recv string) (string, bool) {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return recv, e.Name == recv
	case *ast.SelectorExpr:
		field, ok := receiverField(e.X, recv)
		if !ok {
			return "", false
		}
		if field == recv {
			return e.Sel.Name, true
		}
		return field, true
	case *ast.IndexExpr:
		return receiverField(e.X, recv)
	case *ast.IndexListExpr:
		return receiverField(e.X, recv)
	case *ast.StarExpr:
		return receiverField(e.X, recv)
	case *ast.SliceExpr:
		return receiverField(e.X, recv)
	default:
		return "", false
	}
}
