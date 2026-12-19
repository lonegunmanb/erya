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
		if isTestFile(pass, file) || isGeneratedTestMainFile(pass, file) {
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

func isGeneratedTestMainFile(pass *analysis.Pass, file *ast.File) bool {
	if pass.Pkg.Name() != "main" {
		return false
	}
	tokenFile := pass.Fset.File(file.Pos())
	if tokenFile == nil {
		return false
	}
	name := filepath.ToSlash(tokenFile.Name())
	base := filepath.Base(name)
	if base == "_testmain.go" {
		return true
	}
	return strings.HasSuffix(pass.Pkg.Path(), ".test") && !strings.HasSuffix(base, ".go")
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
	_, fn := resolvedCallFunc(pass, call)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "errors" || fn.Name() != "New" {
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
	decl    *ast.FuncDecl
	recv    string
	recvObj *types.Var
}

func checkServiceStructs(pass *analysis.Pass, files []*ast.File) {
	services := make(map[*types.TypeName]bool)
	var methods []pointerMethod
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if method, ok := classifyPointerMethod(pass, fn, services); ok {
				methods = append(methods, method)
			}
		}
	}
	ordered := make([]*types.TypeName, 0, len(services))
	for obj := range services {
		ordered = append(ordered, obj)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Name() < ordered[j].Name() })
	checker := fieldChecker{
		pass:     pass,
		reported: make(map[token.Pos]bool),
		visiting: make(map[types.Type]bool),
	}
	for _, obj := range ordered {
		checker.checkType(obj.Type(), obj.Name(), obj.Pos())
	}
	for _, method := range methods {
		checkMethodMutations(pass, method)
	}
}

func classifyPointerMethod(pass *analysis.Pass, decl *ast.FuncDecl, services map[*types.TypeName]bool) (pointerMethod, bool) {
	if decl.Recv == nil || len(decl.Recv.List) == 0 {
		return pointerMethod{}, false
	}
	recvField := decl.Recv.List[0]
	ptr, ok := types.Unalias(pass.TypesInfo.TypeOf(recvField.Type)).(*types.Pointer)
	if !ok {
		return pointerMethod{}, false
	}
	named, ok := types.Unalias(ptr.Elem()).(*types.Named)
	if !ok || named.Obj() == nil {
		return pointerMethod{}, false
	}
	if named.Obj().Pkg() == pass.Pkg {
		if _, isStruct := named.Underlying().(*types.Struct); isStruct {
			services[named.Obj()] = true
		}
	}
	method := pointerMethod{decl: decl}
	if len(recvField.Names) > 0 {
		ident := recvField.Names[0]
		method.recv = ident.Name
		if obj, ok := pass.TypesInfo.ObjectOf(ident).(*types.Var); ok {
			method.recvObj = obj
		}
	}
	return method, true
}

type fieldChecker struct {
	pass     *analysis.Pass
	reported map[token.Pos]bool
	visiting map[types.Type]bool
}

func (c *fieldChecker) checkType(typ types.Type, fieldName string, pos token.Pos) {
	c.checkTypeWithLoggerExemption(typ, fieldName, pos, true)
}

func (c *fieldChecker) checkTypeWithLoggerExemption(typ types.Type, fieldName string, pos token.Pos, allowLoggerExemption bool) {
	if typ == nil {
		return
	}
	typ = types.Unalias(typ)
	if allowLoggerExemption && isSlogLoggerPointerType(typ) {
		return
	}
	switch t := typ.(type) {
	case *types.Named:
		if c.visiting[t] {
			return
		}
		c.visiting[t] = true
		c.checkTypeWithLoggerExemption(t.Underlying(), fieldName, pos, false)
		delete(c.visiting, t)
	case *types.Pointer:
		c.reportField(pos, fieldName)
	case *types.Struct:
		c.checkStruct(t, fieldName, pos)
	case *types.Map, *types.Slice, *types.Chan, *types.Signature, *types.Interface:
		c.reportField(pos, fieldName)
	case *types.Array:
		c.checkType(t.Elem(), fieldName, pos)
	}
}

func (c *fieldChecker) checkStruct(st *types.Struct, fallbackName string, fallbackPos token.Pos) {
	if st == nil {
		return
	}
	for i := 0; i < st.NumFields(); i++ {
		field := st.Field(i)
		name, pos := field.Name(), field.Pos()
		if !c.isCurrentPackageField(field) {
			name, pos = fallbackName, fallbackPos
		}
		c.checkType(field.Type(), name, pos)
	}
}

func (c *fieldChecker) isCurrentPackageField(field *types.Var) bool {
	if field.Pos() == token.NoPos {
		return false
	}
	if field.Pkg() == c.pass.Pkg {
		return true
	}
	if field.Pkg() != nil {
		return false
	}
	return c.pass.Fset.File(field.Pos()) != nil
}

func (c *fieldChecker) reportField(pos token.Pos, fieldName string) {
	if c.reported[pos] {
		return
	}
	c.reported[pos] = true
	report(c.pass, pos, fmt.Sprintf(msgHP005, fieldName))
}

func isSlogLoggerPointerType(typ types.Type) bool {
	ptr, ok := typ.(*types.Pointer)
	return ok && isSlogLoggerPointer(ptr)
}

func isSlogLoggerPointer(ptr *types.Pointer) bool {
	named, ok := types.Unalias(ptr.Elem()).(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Pkg().Path() == "log/slog" && named.Obj().Name() == "Logger"
}

func checkMethodMutations(pass *analysis.Pass, method pointerMethod) {
	if method.decl.Body == nil || method.recv == "" || method.recv == "_" || method.recvObj == nil {
		return
	}
	ast.Inspect(method.decl.Body, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				checkMutatedReceiverExpr(pass, method, lhs, lhs.Pos())
			}
		case *ast.IncDecStmt:
			checkMutatedReceiverExpr(pass, method, n.X, n.X.Pos())
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				if field, ok := receiverField(pass, method, n.X); ok {
					report(pass, n.Pos(), fmt.Sprintf(msgHP005, field))
				}
			}
		}
		return true
	})
}

func checkMutatedReceiverExpr(pass *analysis.Pass, method pointerMethod, expr ast.Expr, pos token.Pos) {
	if field, ok := receiverField(pass, method, expr); ok {
		report(pass, pos, fmt.Sprintf(msgHP005, field))
	}
}

func receiverField(pass *analysis.Pass, method pointerMethod, expr ast.Expr) (string, bool) {
	field, ok := receiverSelectorField(pass, method.recvObj, expr)
	if !ok {
		return "", false
	}
	if field == "" {
		return method.recv, true
	}
	return field, true
}

func receiverSelectorField(pass *analysis.Pass, recvObj *types.Var, expr ast.Expr) (string, bool) {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return "", pass.TypesInfo.ObjectOf(e) == recvObj
	case *ast.SelectorExpr:
		field, ok := receiverSelectorField(pass, recvObj, e.X)
		if !ok {
			return "", false
		}
		if field == "" {
			return e.Sel.Name, true
		}
		return field, true
	case *ast.IndexExpr:
		return receiverSelectorField(pass, recvObj, e.X)
	case *ast.IndexListExpr:
		return receiverSelectorField(pass, recvObj, e.X)
	case *ast.StarExpr:
		return receiverSelectorField(pass, recvObj, e.X)
	case *ast.SliceExpr:
		return receiverSelectorField(pass, recvObj, e.X)
	case *ast.TypeAssertExpr:
		return receiverSelectorField(pass, recvObj, e.X)
	default:
		return "", false
	}
}
