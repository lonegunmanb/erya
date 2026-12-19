package specgen

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/constant"
	"go/format"
	"go/token"
	"go/types"
	pathpkg "path"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
)

const actorspecImportPath = "github.com/lonegunmanb/erya/internal/actorspec"

type enumConstInfo struct {
	EnumName string
	Literal  string
}

type specParser struct {
	filePath      string
	fset          *token.FileSet
	file          *ast.File
	pkg           *types.Package
	pkgName       string
	info          *types.Info
	actorspecQual string
	ir            *ActorSpecIR
	enums         map[string]*EnumIR
	enumOrder     []string
	enumConsts    map[string]enumConstInfo
	enumConstObjs map[*types.Const]enumConstInfo
	specStruct    string
	ctrlFieldType map[string]string
	domainOutcome map[string]string
}

type methodDirectives struct {
	isRPC         bool
	query         bool
	trigger       string
	reminder      string
	isInvariant   bool
	invariantName string
	isLiveness    bool
	livenessName  string
}

type actionCtx struct {
	act        *ActionIR
	recv       string
	reqParam   string
	localVars  map[string]string
	localObjs  map[types.Object]string
	errLocals  map[string]bool
	errObjects map[types.Object]bool
}

type stageCut struct {
	reason CutReason
	guard  *ExprIR
	stmt   *StmtIR
}

// ParseSpecFile loads specFile with go/packages and parses it into ActorSpecIR.
func ParseSpecFile(specFile string) (*ActorSpecIR, error) {
	abs, err := filepath.Abs(specFile)
	if err != nil {
		return nil, fmt.Errorf("specgen: resolve %s: %w", specFile, err)
	}
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax |
			packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports,
		Dir: filepath.Dir(abs),
	}
	pkgs, err := packages.Load(cfg, "file="+abs)
	if err != nil {
		return nil, fmt.Errorf("specgen: load %s: %w", specFile, err)
	}
	if len(pkgs) != 1 {
		return nil, fmt.Errorf("specgen: expected 1 package for %s, got %d", specFile, len(pkgs))
	}
	pkg := pkgs[0]
	if len(pkg.Errors) > 0 {
		return nil, fmt.Errorf("specgen: load %s: %w", specFile, pkg.Errors[0])
	}
	file := findSyntaxFile(pkg, abs, specFile)
	if file == nil {
		return nil, fmt.Errorf("specgen: syntax for %s not found in package %s", specFile, pkg.PkgPath)
	}
	p := &specParser{
		filePath:      specFile,
		fset:          pkg.Fset,
		file:          file,
		pkg:           pkg.Types,
		pkgName:       pkg.Name,
		info:          pkg.TypesInfo,
		actorspecQual: "actorspec",
		enums:         map[string]*EnumIR{},
		enumConsts:    map[string]enumConstInfo{},
		enumConstObjs: map[*types.Const]enumConstInfo{},
		ctrlFieldType: map[string]string{},
		domainOutcome: map[string]string{},
	}
	return p.parse()
}

// LoadAndValidate parses specFile and runs [SPEC001]-[SPEC007] validation.
func LoadAndValidate(specFile string) (*ActorSpecIR, error) {
	ir, err := ParseSpecFile(specFile)
	if err != nil {
		return nil, err
	}
	if err := ValidateIR(ir); err != nil {
		return nil, err
	}
	return ir, nil
}

func findSyntaxFile(pkg *packages.Package, abs, specFile string) *ast.File {
	for _, f := range pkg.Syntax {
		name := filepath.Clean(pkg.Fset.Position(f.Pos()).Filename)
		if name == filepath.Clean(abs) || name == filepath.Clean(specFile) {
			return f
		}
	}
	return nil
}

func (p *specParser) parse() (*ActorSpecIR, error) {
	ir := &ActorSpecIR{File: p.filePath, Package: p.pkgName, Imports: map[string]string{}}
	p.ir = ir
	p.parseImports()
	p.collectEnums()
	specStruct, err := p.parseActorSpecDirective()
	if err != nil {
		return nil, err
	}
	p.specStruct = specStruct
	if err := p.parseBounds(); err != nil {
		return nil, err
	}
	if err := p.parseCtrlStruct(); err != nil {
		return nil, err
	}
	if err := p.parseSpecStruct(specStruct); err != nil {
		return nil, err
	}
	if err := p.parseInterfaces(); err != nil {
		return nil, err
	}
	if err := p.parseStructTypes(specStruct); err != nil {
		return nil, err
	}
	if err := p.parseMethods(); err != nil {
		return nil, err
	}
	return ir, nil
}

func (p *specParser) parseImports() {
	for _, imp := range p.file.Imports {
		importPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		qual := pathpkg.Base(importPath)
		if imp.Name != nil && imp.Name.Name != "" && imp.Name.Name != "_" && imp.Name.Name != "." {
			qual = imp.Name.Name
		}
		p.ir.Imports[qual] = importPath
		if importPath == actorspecImportPath {
			p.actorspecQual = qual
		}
	}
}

func (p *specParser) lineCol(pos token.Pos) (int, int) {
	if pos == token.NoPos {
		return 0, 0
	}
	position := p.fset.Position(pos)
	return position.Line, position.Column
}

func (p *specParser) diag(pos token.Pos, code, format string, args ...any) error {
	line, col := p.lineCol(pos)
	return specDiag(p.filePath, line, col, code, format, args...)
}

func (p *specParser) exprText(e ast.Expr) string {
	var buf bytes.Buffer
	if err := format.Node(&buf, p.fset, e); err != nil {
		return ""
	}
	return buf.String()
}

func (p *specParser) exprGoType(e ast.Expr) string {
	if p.info == nil {
		return ""
	}
	t := p.info.TypeOf(e)
	if t == nil {
		return ""
	}
	return p.typeString(types.Default(t))
}

func (p *specParser) typeString(t types.Type) string {
	if t == nil {
		return ""
	}
	qual := func(pkg *types.Package) string {
		if pkg == nil || (p.pkg != nil && pkg.Path() == p.pkg.Path()) {
			return ""
		}
		return pkg.Name()
	}
	return types.TypeString(t, qual)
}

func (p *specParser) collectEnums() {
	for _, decl := range p.file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, spec := range gd.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			if id, ok := ts.Type.(*ast.Ident); ok && id.Name == "string" {
				line, _ := p.lineCol(ts.Pos())
				p.enums[ts.Name.Name] = &EnumIR{Name: ts.Name.Name, Underlying: "string", Line: line}
				p.enumOrder = append(p.enumOrder, ts.Name.Name)
			}
		}
	}
	p.ir.Enums = make([]EnumIR, 0, len(p.enumOrder))
	for _, decl := range p.file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		p.collectEnumConsts(gd)
	}
	for _, name := range p.enumOrder {
		p.ir.Enums = append(p.ir.Enums, *p.enums[name])
	}
}

func (p *specParser) collectEnumConsts(gd *ast.GenDecl) {
	lastType := ""
	for _, spec := range gd.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		if vs.Type != nil {
			if id, ok := vs.Type.(*ast.Ident); ok {
				lastType = id.Name
			}
		}
		for i, name := range vs.Names {
			enumName, lit, ok := p.enumConstValue(name, vs, i, lastType)
			if !ok {
				continue
			}
			enum := p.enums[enumName]
			if enum == nil {
				continue
			}
			enum.Values = append(enum.Values, EnumValIR{ConstName: name.Name, Literal: lit})
			entry := enumConstInfo{EnumName: enumName, Literal: lit}
			p.enumConsts[name.Name] = entry
			if p.info != nil {
				if obj, ok := p.info.Defs[name].(*types.Const); ok && obj != nil {
					p.enumConstObjs[obj] = entry
				}
			}
		}
	}
}

func (p *specParser) enumConstValue(name *ast.Ident, vs *ast.ValueSpec, idx int, fallbackType string) (string, string, bool) {
	if p.info != nil {
		if obj, ok := p.info.Defs[name].(*types.Const); ok && obj != nil {
			enumName := namedTypeName(obj.Type())
			if p.enums[enumName] != nil {
				v := obj.Val()
				if v != nil && v.Kind() == constant.String {
					return enumName, constant.StringVal(v), true
				}
			}
			return "", "", false
		}
	}
	if p.enums[fallbackType] == nil || idx >= len(vs.Values) {
		return "", "", false
	}
	lit, ok := stringLiteral(vs.Values[idx])
	if !ok {
		return "", "", false
	}
	return fallbackType, lit, true
}

func stringLiteral(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	v, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return v, true
}

func (p *specParser) parseActorSpecDirective() (string, error) {
	for _, decl := range p.file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, spec := range gd.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			tokens := directiveTokens(gd.Doc, ts.Doc)
			if !hasToken(tokens, "erya:actor_spec") {
				continue
			}
			opts := parseKVTokens(tokens, "erya:actor_spec")
			p.ir.SpecName = opts["name"]
			p.ir.ActorType = opts["actor_type"]
			p.ir.CtrlType = opts["ctrl"]
			p.ir.DomainType = opts["domain_state"]
			p.ir.Boundary = opts["boundary"]
			p.ir.AckReminderName = opts["ack_reminder"]
			if p.ir.SpecName == "" || p.ir.ActorType == "" || p.ir.CtrlType == "" || p.ir.DomainType == "" {
				return "", p.diag(directiveCommentPos(gd.Pos(), gd.Doc, ts.Doc), "SPEC001", "actor_spec directive requires name, actor_type, ctrl, domain_state")
			}
			return ts.Name.Name, nil
		}
	}
	return "", p.diag(p.file.Package, "SPEC001", "missing //erya:actor_spec directive on spec struct")
}

func (p *specParser) parseBounds() error {
	for _, cg := range p.file.Comments {
		for _, c := range cg.List {
			b, ok, err := p.parseBoundDirective(c)
			if err != nil {
				return err
			}
			if ok {
				p.ir.Bounds = append(p.ir.Bounds, b)
			}
		}
	}
	return nil
}

func (p *specParser) parseBoundDirective(c *ast.Comment) (BoundIR, bool, error) {
	text := strings.TrimSpace(strings.TrimPrefix(c.Text, "//"))
	tokens := directiveFields(text)
	if len(tokens) == 0 || tokens[0] != "tla:bound" {
		return BoundIR{}, false, nil
	}
	var b BoundIR
	b.Line, _ = p.lineCol(c.Pos())
	for _, tok := range tokens[1:] {
		if err := p.applyBoundToken(c, &b, tok); err != nil {
			return BoundIR{}, false, err
		}
	}
	if err := p.validateBoundDirective(c, b); err != nil {
		return BoundIR{}, false, err
	}
	return b, true, nil
}

func (p *specParser) applyBoundToken(c *ast.Comment, b *BoundIR, tok string) error {
	k, v, ok := strings.Cut(tok, "=")
	if !ok {
		return nil
	}
	switch k {
	case "name":
		b.Name = v
	case "int":
		n, err := strconv.Atoi(v)
		if err != nil {
			return p.diag(c.Pos(), "SPEC001", "invalid int bound %q", v)
		}
		b.IsIntRange = true
		b.MaxInt = n
	case "set":
		vals, err := parseQuotedSet(v)
		if err != nil {
			return p.diag(c.Pos(), "SPEC001", "invalid set bound %q: %v", v, err)
		}
		b.Values = vals
	}
	return nil
}

func (p *specParser) validateBoundDirective(c *ast.Comment, b BoundIR) error {
	if b.Name == "" {
		return p.diag(c.Pos(), "SPEC001", "tla:bound requires a name")
	}
	if b.IsIntRange && len(b.Values) > 0 {
		return p.diag(c.Pos(), "SPEC001", "tla:bound %q must declare either int or set, not both", b.Name)
	}
	if !b.IsIntRange && len(b.Values) == 0 {
		return p.diag(c.Pos(), "SPEC001", "tla:bound %q must declare a non-empty int or set", b.Name)
	}
	if b.IsIntRange && b.MaxInt < 0 {
		return p.diag(c.Pos(), "SPEC001", "tla:bound %q int must be non-negative", b.Name)
	}
	return nil
}

func parseQuotedSet(v string) ([]string, error) {
	s := strings.TrimSpace(v)
	if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
		return nil, fmt.Errorf("expected {..}")
	}
	s = s[1 : len(s)-1]
	var out []string
	for i := 0; i < len(s); {
		switch s[i] {
		case ' ', '\t', ',':
			i++
			continue
		case '"':
			j := i + 1
			for j < len(s) {
				if s[j] == '\\' {
					j += 2
					continue
				}
				if s[j] == '"' {
					break
				}
				j++
			}
			if j >= len(s) {
				return nil, fmt.Errorf("unterminated string")
			}
			lit, err := strconv.Unquote(s[i : j+1])
			if err != nil {
				return nil, err
			}
			out = append(out, lit)
			i = j + 1
		default:
			return nil, fmt.Errorf("unexpected character %q", s[i])
		}
	}
	return out, nil
}

func (p *specParser) parseCtrlStruct() error {
	ts := p.findTypeSpec(p.ir.CtrlType)
	if ts == nil {
		return p.diag(p.file.Package, "SPEC001", "control struct %q not declared", p.ir.CtrlType)
	}
	st, ok := ts.Type.(*ast.StructType)
	if !ok {
		return p.diag(ts.Pos(), "SPEC001", "control type %q must be a struct", p.ir.CtrlType)
	}
	for _, field := range st.Fields.List {
		if len(field.Names) == 0 {
			return p.diag(field.Pos(), "SPEC001", "embedded fields are not supported in control struct")
		}
		dirs := parseFieldDirectives(field.Doc, field.Comment)
		for _, name := range field.Names {
			f, err := p.buildCtrlField(field, name.Name, dirs)
			if err != nil {
				return err
			}
			p.ir.CtrlFields = append(p.ir.CtrlFields, f)
			p.ctrlFieldType[name.Name] = f.GoType
		}
	}
	return nil
}

func (p *specParser) buildCtrlField(field *ast.Field, name string, dirs fieldDirectives) (CtrlFieldIR, error) {
	line, col := p.lineCol(field.Pos())
	f := CtrlFieldIR{
		Name:        name,
		GoType:      p.exprText(field.Type),
		DefaultExpr: dirs.defaultExpr,
		BoundName:   dirs.boundName,
		Line:        line,
		Col:         col,
	}
	switch t := field.Type.(type) {
	case *ast.ArrayType:
		if t.Len != nil {
			return f, p.diag(field.Pos(), "SPEC001", "control field %q must use a slice []T, not fixed-size array [N]T", name)
		}
		f.ElemGoType = p.exprText(t.Elt)
		f.Kind = FieldSeq
		if dirs.isSet {
			f.Kind = FieldSet
		}
	case *ast.MapType:
		if dirs.badDomain {
			return f, p.diag(field.Pos(), "SPEC001", "invalid tla:domain directive on control field %q (expected KeyBound->ValBound)", name)
		}
		f.Kind = FieldMap
		f.KeyGoType = p.exprText(t.Key)
		f.ElemGoType = p.exprText(t.Value)
		if dirs.keyBound != "" || dirs.valBound != "" {
			f.BoundName = dirs.keyBound
			f.ValBoundName = dirs.valBound
		}
	default:
		f.Kind = FieldScalar
	}
	if dirs.defaultExpr != "" && f.Kind != FieldScalar {
		return f, p.diag(field.Pos(), "SPEC001", "default is only supported on scalar fields")
	}
	return f, nil
}

func (p *specParser) parseSpecStruct(name string) error {
	ts := p.findTypeSpec(name)
	if ts == nil {
		return p.diag(p.file.Package, "SPEC001", "spec struct %q not declared", name)
	}
	st, ok := ts.Type.(*ast.StructType)
	if !ok {
		return p.diag(ts.Pos(), "SPEC001", "spec type %q must be a struct", name)
	}
	for _, field := range st.Fields.List {
		if len(field.Names) == 0 {
			continue
		}
		switch field.Names[0].Name {
		case "dom":
			p.ir.DomainIface = p.exprText(field.Type)
		case "fx":
			p.ir.EffectsIface = p.exprText(field.Type)
		}
	}
	return nil
}

func (p *specParser) parseInterfaces() error {
	if p.ir.DomainIface != "" {
		methods, err := p.parseInterfaceMethods(p.ir.DomainIface)
		if err != nil {
			return err
		}
		p.ir.DomainMethods = methods
		for _, m := range methods {
			if len(m.Results) > 0 {
				p.domainOutcome[m.Name] = m.Results[0]
			}
		}
	}
	if p.ir.EffectsIface == "" {
		return nil
	}
	methods, err := p.parseInterfaceMethods(p.ir.EffectsIface)
	if err != nil {
		return err
	}
	p.ir.EffectsMethods = methods
	return nil
}

func (p *specParser) parseInterfaceMethods(ifaceName string) ([]MethodSigIR, error) {
	ts := p.findTypeSpec(ifaceName)
	if ts == nil {
		return nil, p.diag(p.file.Package, "SPEC001", "interface %q not declared", ifaceName)
	}
	it, ok := ts.Type.(*ast.InterfaceType)
	if !ok {
		return nil, p.diag(ts.Pos(), "SPEC001", "type %q must be an interface", ifaceName)
	}
	var sigs []MethodSigIR
	for _, field := range it.Methods.List {
		if len(field.Names) == 0 {
			continue // embedded marker interface such as actorspec.Domain
		}
		ft, ok := field.Type.(*ast.FuncType)
		if !ok {
			return nil, p.diag(field.Pos(), "SPEC001", "interface %s member must be a method", ifaceName)
		}
		names, typesList := flattenParamList(p, ft.Params)
		resultTypes := flattenResultList(p, ft.Results)
		line, col := p.lineCol(field.Pos())
		sigs = append(sigs, MethodSigIR{
			Name:       field.Names[0].Name,
			ParamNames: names,
			ParamTypes: typesList,
			Results:    resultTypes,
			Line:       line,
			Col:        col,
		})
	}
	return sigs, nil
}

func flattenParamList(p *specParser, fl *ast.FieldList) ([]string, []string) {
	var names, typenames []string
	if fl == nil {
		return names, typenames
	}
	for _, field := range fl.List {
		t := p.exprText(field.Type)
		if len(field.Names) == 0 {
			names = append(names, "")
			typenames = append(typenames, t)
			continue
		}
		for _, n := range field.Names {
			names = append(names, n.Name)
			typenames = append(typenames, t)
		}
	}
	return names, typenames
}

func flattenResultList(p *specParser, fl *ast.FieldList) []string {
	if fl == nil {
		return nil
	}
	var out []string
	for _, field := range fl.List {
		t := p.exprText(field.Type)
		n := len(field.Names)
		if n == 0 {
			n = 1
		}
		for i := 0; i < n; i++ {
			out = append(out, t)
		}
	}
	return out
}

func (p *specParser) parseStructTypes(specStruct string) error {
	for _, decl := range p.file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, spec := range gd.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok || ts.Name.Name == p.ir.CtrlType || ts.Name.Name == p.ir.DomainType || ts.Name.Name == specStruct {
				continue
			}
			declNode := &ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{ts}}
			var buf bytes.Buffer
			if err := format.Node(&buf, p.fset, declNode); err != nil {
				return p.diag(ts.Pos(), "SPEC002", "cannot format struct declaration: %v", err)
			}
			structIR := StructTypeIR{Name: ts.Name.Name, GoDecl: buf.String()}
			for _, field := range st.Fields.List {
				bound := parseFieldDirectives(field.Doc, field.Comment).setOf
				for _, n := range field.Names {
					structIR.Fields = append(structIR.Fields, StructFieldIR{
						Name:   n.Name,
						GoType: p.exprText(field.Type),
						Bound:  bound,
					})
				}
			}
			p.ir.StructTypes = append(p.ir.StructTypes, structIR)
		}
	}
	return nil
}

func (p *specParser) parseMethods() error {
	for _, decl := range p.file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || fn.Body == nil {
			continue
		}
		if !receiverMatchesSpec(fn, p.specStruct) {
			continue
		}
		dirs := parseMethodDirectives(fn.Doc)
		switch {
		case dirs.isRPC:
			act, err := p.parseAction(fn, dirs)
			if err != nil {
				return err
			}
			p.ir.Actions = append(p.ir.Actions, *act)
		case dirs.isInvariant:
			inv, err := p.parseInvariant(fn, dirs.invariantName)
			if err != nil {
				return err
			}
			p.ir.Invariants = append(p.ir.Invariants, inv)
		case dirs.isLiveness:
			live, err := p.parseLiveness(fn, dirs.livenessName)
			if err != nil {
				return err
			}
			p.ir.Liveness = append(p.ir.Liveness, live)
		}
	}
	return nil
}

func parseMethodDirectives(cg *ast.CommentGroup) methodDirectives {
	var out methodDirectives
	tokens := directiveTokens(cg)
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		switch tok {
		case "erya:rpc":
			out.isRPC = true
		case "tla:invariant":
			i = parseNamedDirective(tokens, i, &out.isInvariant, &out.invariantName)
		case "tla:liveness":
			i = parseNamedDirective(tokens, i, &out.isLiveness, &out.livenessName)
		default:
			applyRPCDirective(&out, tok)
		}
	}
	if out.isRPC && out.trigger == "" {
		out.trigger = "rpc"
	}
	return out
}

func parseNamedDirective(tokens []string, i int, flag *bool, name *string) int {
	*flag = true
	if i+1 >= len(tokens) {
		return i
	}
	if k, v, ok := strings.Cut(tokens[i+1], "="); ok && k == "name" {
		*name = v
		return i + 1
	}
	return i
}

func applyRPCDirective(out *methodDirectives, tok string) {
	if !out.isRPC {
		return
	}
	k, v, ok := strings.Cut(tok, "=")
	if !ok {
		return
	}
	switch k {
	case "query":
		out.query = v == "true"
	case "trigger":
		out.trigger = v
	case "reminder":
		out.reminder = v
	}
}

func (p *specParser) parseAction(fn *ast.FuncDecl, dirs methodDirectives) (*ActionIR, error) {
	recv := receiverName(fn)
	reqParam, reqType := actionRequest(fn.Type)
	line, col := p.lineCol(fn.Pos())
	act := &ActionIR{
		Name:         fn.Name.Name,
		Query:        dirs.query,
		ReminderName: dirs.reminder,
		ReqParam:     reqParam,
		ReqType:      reqType,
		RespType:     firstResultType(p, fn.Type),
		Line:         line,
		Col:          col,
	}
	switch dirs.trigger {
	case "rpc":
		act.Trigger = TriggerRPC
	case "wake":
		act.Trigger = TriggerWake
	default:
		return nil, p.diag(fn.Pos(), "SPEC002", "unknown //erya:rpc trigger %q", dirs.trigger)
	}
	actx := newActionCtx(act, recv, reqParam)
	if dirs.query {
		if err := p.parseQueryBody(fn.Body, actx); err != nil {
			return nil, err
		}
		return act, nil
	}
	stages, err := p.parseActionStages(fn.Body, actx)
	if err != nil {
		return nil, err
	}
	act.Stages = stages
	return act, nil
}

func newActionCtx(act *ActionIR, recv, reqParam string) *actionCtx {
	return &actionCtx{
		act:        act,
		recv:       recv,
		reqParam:   reqParam,
		localVars:  map[string]string{},
		localObjs:  map[types.Object]string{},
		errLocals:  map[string]bool{},
		errObjects: map[types.Object]bool{},
	}
}

func receiverName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 || len(fn.Recv.List[0].Names) == 0 {
		return "s"
	}
	return fn.Recv.List[0].Names[0].Name
}

func receiverMatchesSpec(fn *ast.FuncDecl, specStruct string) bool {
	if specStruct == "" || fn.Recv == nil || len(fn.Recv.List) == 0 {
		return false
	}
	t := fn.Recv.List[0].Type
	for {
		switch x := t.(type) {
		case *ast.ParenExpr:
			t = x.X
		case *ast.StarExpr:
			t = x.X
		case *ast.IndexExpr:
			t = x.X
		case *ast.IndexListExpr:
			t = x.X
		default:
			id, ok := t.(*ast.Ident)
			return ok && id.Name == specStruct
		}
	}
}

func actionRequest(ft *ast.FuncType) (string, string) {
	if ft.Params == nil || len(ft.Params.List) == 0 {
		return "", ""
	}
	field := ft.Params.List[0]
	name := ""
	if len(field.Names) > 0 {
		name = field.Names[0].Name
	}
	typeExpr := field.Type
	return name, exprString(typeExpr)
}

func firstResultType(p *specParser, ft *ast.FuncType) string {
	if ft.Results == nil || len(ft.Results.List) == 0 {
		return ""
	}
	return p.exprText(ft.Results.List[0].Type)
}

func (p *specParser) parseQueryBody(body *ast.BlockStmt, actx *actionCtx) error {
	actx.act.Query = true
	if err := p.checkQueryReadOnly(actx, body); err != nil {
		return err
	}
	for idx, stmt := range body.List {
		if isSingleFlightStmt(stmt, actx.recv) {
			if err := requireHeadSingleFlight(stmt, idx, p.diag); err != nil {
				return err
			}
			actx.act.SingleFlight = true
			continue
		}
		if _, err := p.parseStmt(stmt, actx, false); err != nil {
			return err
		}
	}
	return nil
}

func (p *specParser) parseActionStages(body *ast.BlockStmt, actx *actionCtx) ([]StageIR, error) {
	var stages []StageIR
	cur := &StageIR{Index: 0}
	for idx, stmt := range body.List {
		if isSingleFlightStmt(stmt, actx.recv) {
			if err := requireHeadSingleFlight(stmt, idx, p.diag); err != nil {
				return nil, err
			}
			actx.act.SingleFlight = true
			continue
		}
		cut, err := p.tryCut(stmt, actx)
		if err != nil {
			return nil, err
		}
		if cut != nil {
			cur.Cut = cut.reason
			cur.CutGuard = cut.guard
			cur.CutStmt = cut.stmt
			stages = append(stages, *cur)
			cur = &StageIR{Index: len(stages)}
			continue
		}
		parsed, err := p.parseStmt(stmt, actx, false)
		if err != nil {
			return nil, err
		}
		if parsed != nil {
			cur.Stmts = append(cur.Stmts, *parsed)
		}
	}
	cur.Cut = CutEndOfTurn
	stages = append(stages, *cur)
	return stages, nil
}

func (p *specParser) tryCut(stmt ast.Stmt, actx *actionCtx) (*stageCut, error) {
	if es, ok := stmt.(*ast.ExprStmt); ok {
		if call, ok := es.X.(*ast.CallExpr); ok {
			if _, _, isFx := isFxCallExpr(call, actx.recv); isFx {
				parsed, err := p.parseBareEffectsCallStmt(call, actx)
				if err != nil {
					return nil, err
				}
				return &stageCut{reason: CutEffectsCall, stmt: parsed}, nil
			}
			if reason, ok := p.cutReasonForCall(call, actx.recv); ok {
				parsed, err := p.parseExprStmt(es, actx, false)
				if err != nil {
					return nil, err
				}
				return &stageCut{reason: reason, stmt: parsed}, nil
			}
		}
	}
	if as, ok := stmt.(*ast.AssignStmt); ok && len(as.Rhs) == 1 {
		if _, _, isFx := isFxCallExpr(as.Rhs[0], actx.recv); isFx {
			parsed, err := p.parseEffectsCallStmt(as, actx)
			if err != nil {
				return nil, err
			}
			return &stageCut{reason: CutEffectsCall, stmt: parsed}, nil
		}
	}
	if is, ok := stmt.(*ast.IfStmt); ok && is.Init == nil && is.Else == nil && len(is.Body.List) == 1 {
		if cut, err, matched := p.tryConditionalCut(is, actx); matched {
			return cut, err
		}
	}
	return nil, nil
}

func (p *specParser) tryConditionalCut(is *ast.IfStmt, actx *actionCtx) (*stageCut, error, bool) {
	es, ok := is.Body.List[0].(*ast.ExprStmt)
	if !ok {
		return nil, nil, false
	}
	call, ok := es.X.(*ast.CallExpr)
	if !ok {
		return nil, nil, false
	}
	reason, ok := p.cutReasonForCall(call, actx.recv)
	if !ok {
		return nil, nil, false
	}
	cond, err := p.parseExpr(is.Cond, actx)
	if err != nil {
		return nil, err, true
	}
	parsed, err := p.parseExprStmt(es, actx, false)
	if err != nil {
		return nil, err, true
	}
	return &stageCut{reason: reason, guard: &cond, stmt: parsed}, nil, true
}

func (p *specParser) cutReasonForCall(call *ast.CallExpr, recv string) (CutReason, bool) {
	switch {
	case isRecvCall(call, recv, "WakeSelf"):
		return CutWakeSelf, true
	case isRecvCall(call, recv, "ScheduleReminder"):
		return CutScheduleReminder, true
	case isRecvCall(call, recv, "CancelReminder"):
		return CutCancelReminder, true
	}
	return "", false
}

func requireHeadSingleFlight(stmt ast.Stmt, idx int, diag func(token.Pos, string, string, ...any) error) error {
	if idx != 0 {
		return diag(stmt.Pos(), "SPEC002", "s.SingleFlight() is only allowed at the start of an action body")
	}
	return nil
}

func isSingleFlightStmt(stmt ast.Stmt, recv string) bool {
	es, ok := stmt.(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := es.X.(*ast.CallExpr)
	return ok && isRecvCall(call, recv, "SingleFlight")
}

func (p *specParser) parseStmt(stmt ast.Stmt, actx *actionCtx, nested bool) (*StmtIR, error) {
	switch s := stmt.(type) {
	case *ast.AssignStmt:
		return p.parseAssignStmt(s, actx)
	case *ast.ExprStmt:
		return p.parseExprStmt(s, actx, nested)
	case *ast.IfStmt:
		return p.parseIfStmt(s, actx)
	case *ast.SwitchStmt:
		return p.parseSwitchStmt(s, actx)
	case *ast.ReturnStmt:
		return p.parseReturnStmt(s, actx)
	case *ast.ForStmt, *ast.RangeStmt, *ast.GoStmt, *ast.DeferStmt, *ast.SelectStmt:
		return nil, p.diag(stmt.Pos(), "SPEC002", "forbidden Go statement %T in actor spec", stmt)
	default:
		return nil, p.diag(stmt.Pos(), "SPEC002", "unsupported statement %T in actor spec", stmt)
	}
}

func (p *specParser) parseAssignStmt(as *ast.AssignStmt, actx *actionCtx) (*StmtIR, error) {
	if as.Tok != token.DEFINE && as.Tok != token.ASSIGN {
		return nil, p.diag(as.Pos(), "SPEC002", "unsupported assignment operator %s", as.Tok)
	}
	if len(as.Rhs) == 1 {
		if _, _, isFx := isFxCallExpr(as.Rhs[0], actx.recv); isFx {
			return p.parseEffectsCallStmt(as, actx)
		}
	}
	if as.Tok == token.DEFINE {
		if len(as.Lhs) != 1 || len(as.Rhs) != 1 {
			return nil, p.diag(as.Pos(), "SPEC002", "only single-variable local definitions are supported")
		}
		id, ok := as.Lhs[0].(*ast.Ident)
		if !ok {
			return nil, p.diag(as.Lhs[0].Pos(), "SPEC002", "local definition target must be an identifier")
		}
		expr, err := p.parseExpr(as.Rhs[0], actx)
		if err != nil {
			return nil, err
		}
		if id.Name != "_" {
			typ := p.localVarType(id, as.Rhs[0])
			actx.localVars[id.Name] = typ
			if obj := p.identObject(id); obj != nil {
				actx.localObjs[obj] = typ
			}
		}
		line, col := p.lineCol(as.Pos())
		return &StmtIR{Kind: StmtLocalVar, LocalName: id.Name, Expr: &expr, Line: line, Col: col}, nil
	}
	if len(as.Lhs) != 1 || len(as.Rhs) != 1 {
		return nil, p.diag(as.Pos(), "SPEC002", "only single-target assignments are supported")
	}
	field, ok := parseCtrlFieldSel(as.Lhs[0], actx.recv)
	if !ok {
		return nil, p.diag(as.Lhs[0].Pos(), "SPEC002", "assignment target must be s.ctrl.<field>")
	}
	if _, exists := p.ctrlFieldType[field]; !exists {
		return nil, p.diag(as.Lhs[0].Pos(), "SPEC002", "unknown control field %q", field)
	}
	expr, err := p.parseExpr(as.Rhs[0], actx)
	if err != nil {
		return nil, err
	}
	line, col := p.lineCol(as.Pos())
	return &StmtIR{Kind: StmtAssignCtrl, TargetField: field, Expr: &expr, Line: line, Col: col}, nil
}

func (p *specParser) localVarType(id *ast.Ident, rhs ast.Expr) string {
	if p.info != nil {
		if obj, ok := p.info.Defs[id]; ok && obj != nil {
			return p.typeString(obj.Type())
		}
	}
	return p.exprGoType(rhs)
}

func (p *specParser) parseEffectsCallStmt(as *ast.AssignStmt, actx *actionCtx) (*StmtIR, error) {
	call, ok := as.Rhs[0].(*ast.CallExpr)
	if !ok {
		return nil, p.diag(as.Rhs[0].Pos(), "SPEC002", "EffectsCall must be a call")
	}
	method, _, ok := isFxCallExpr(call, actx.recv)
	if !ok {
		return nil, p.diag(call.Pos(), "SPEC002", "s.fx call must use s.fx.<method>")
	}
	args := make([]ExprIR, 0, len(call.Args))
	for _, arg := range call.Args {
		parsed, err := p.parseExpr(arg, actx)
		if err != nil {
			return nil, err
		}
		args = append(args, parsed)
	}
	localName, errLocalName, err := p.effectsLHS(as, actx)
	if err != nil {
		return nil, err
	}
	p.recordLocalResult(as, actx, localName, errLocalName)
	line, col := p.lineCol(call.Pos())
	return &StmtIR{
		Kind:          StmtEffectsCall,
		LocalName:     localName,
		ErrLocalName:  errLocalName,
		EffectsMethod: method,
		EffectsArgs:   args,
		Line:          line,
		Col:           col,
	}, nil
}

func (p *specParser) effectsLHS(as *ast.AssignStmt, actx *actionCtx) (string, string, error) {
	switch len(as.Lhs) {
	case 2:
		id0, ok0 := as.Lhs[0].(*ast.Ident)
		id1, ok1 := as.Lhs[1].(*ast.Ident)
		if !ok0 || !ok1 {
			return "", "", p.diag(as.Pos(), "SPEC002", "EffectsCall result targets must be identifiers")
		}
		return id0.Name, id1.Name, nil
	case 1:
		id, ok := as.Lhs[0].(*ast.Ident)
		if !ok {
			return "", "", p.diag(as.Pos(), "SPEC002", "EffectsCall result target must be an identifier")
		}
		results := p.info.TypeOf(as.Rhs[0])
		if tup, ok := results.(*types.Tuple); ok && tup.Len() == 2 {
			return id.Name, "_", nil
		}
		if tup, ok := results.(*types.Tuple); ok && tup.Len() == 1 {
			if tup.At(0).Type().String() == "error" {
				return "_", id.Name, nil
			}
			return id.Name, "_", nil
		}
		if results != nil && results.String() == "error" {
			return "_", id.Name, nil
		}
		return id.Name, "_", nil
	default:
		return "", "", p.diag(as.Pos(), "SPEC002", "EffectsCall must bind (result, err)")
	}
}

func (p *specParser) recordLocalResult(as *ast.AssignStmt, actx *actionCtx, localName, errLocalName string) {
	lhsFor := func(name string) *ast.Ident {
		for _, lhs := range as.Lhs {
			if id, ok := lhs.(*ast.Ident); ok && id.Name == name {
				return id
			}
		}
		return nil
	}
	if localName != "" && localName != "_" {
		id := lhsFor(localName)
		typ := ""
		if id != nil {
			typ = p.localVarTypeFromAssign(as, id)
			if obj := p.identObject(id); obj != nil {
				actx.localObjs[obj] = typ
			}
		}
		actx.localVars[localName] = typ
	}
	if errLocalName != "" && errLocalName != "_" {
		actx.errLocals[errLocalName] = true
		id := lhsFor(errLocalName)
		if id != nil {
			typ := p.localVarTypeFromAssign(as, id)
			actx.localVars[errLocalName] = typ
			if obj := p.identObject(id); obj != nil {
				actx.errObjects[obj] = true
				actx.localObjs[obj] = typ
			}
		}
	}
}

func (p *specParser) localVarTypeFromAssign(as *ast.AssignStmt, id *ast.Ident) string {
	if p.info != nil {
		if obj, ok := p.info.Defs[id]; ok && obj != nil {
			return p.typeString(obj.Type())
		}
		if tv, ok := p.info.Types[id]; ok && tv.Type != nil {
			return p.typeString(tv.Type)
		}
	}
	return ""
}

func (p *specParser) parseExprStmt(es *ast.ExprStmt, actx *actionCtx, nested bool) (*StmtIR, error) {
	call, ok := es.X.(*ast.CallExpr)
	if !ok {
		return nil, p.diag(es.Pos(), "SPEC002", "expression statement must be an allowed call")
	}
	if method, fxCall, isFx := isFxCallExpr(call, actx.recv); isFx {
		if !nested {
			return nil, p.diag(call.Pos(), "SPEC002", "s.fx.%s must be bound as res, err := s.fx.%s(...)", method, method)
		}
		return p.parseBareEffectsCallStmt(fxCall, actx)
	}
	if p.isActorspecCall(call, "SetAdd") || p.isActorspecCall(call, "SetDel") || p.isActorspecCall(call, "MapSet") {
		return p.parseMutatorStmt(call, actx)
	}
	if sel, ok := callFunSelector(call); ok {
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == actx.recv {
			return p.parseRecvCallStmt(call, sel.Sel.Name, actx)
		}
	}
	return nil, p.diag(call.Pos(), "SPEC002", "function call is not allowed as a statement in actor spec")
}

func (p *specParser) parseBareEffectsCallStmt(call *ast.CallExpr, actx *actionCtx) (*StmtIR, error) {
	method, _, _ := isFxCallExpr(call, actx.recv)
	args, err := p.parseExprList(call.Args, actx)
	if err != nil {
		return nil, err
	}
	line, col := p.lineCol(call.Pos())
	return &StmtIR{Kind: StmtEffectsCall, LocalName: "_", ErrLocalName: "_", EffectsMethod: method, EffectsArgs: args, Line: line, Col: col}, nil
}

func (p *specParser) parseExprList(args []ast.Expr, actx *actionCtx) ([]ExprIR, error) {
	out := make([]ExprIR, 0, len(args))
	for _, arg := range args {
		parsed, err := p.parseExpr(arg, actx)
		if err != nil {
			return nil, err
		}
		out = append(out, parsed)
	}
	return out, nil
}

func (p *specParser) parseRecvCallStmt(call *ast.CallExpr, method string, actx *actionCtx) (*StmtIR, error) {
	switch method {
	case "Require":
		if len(call.Args) != 1 {
			return nil, p.diag(call.Pos(), "SPEC002", "s.Require expects exactly one boolean argument")
		}
		cond, err := p.parseExpr(call.Args[0], actx)
		if err != nil {
			return nil, err
		}
		line, col := p.lineCol(call.Pos())
		return &StmtIR{Kind: StmtRequire, Expr: &cond, Line: line, Col: col}, nil
	case "BranchRequire":
		return nil, p.diag(call.Pos(), "SPEC002", "s.BranchRequire is only allowed at the start of an Eval switch case")
	case "Emit":
		return p.parseEmitStmt(call, actx)
	case "WakeSelf":
		return p.parseWakeStmt(call, actx)
	case "ScheduleReminder":
		return p.parseScheduleStmt(call, actx)
	case "CancelReminder":
		return p.parseCancelStmt(call, actx)
	case "SingleFlight":
		return nil, p.diag(call.Pos(), "SPEC002", "s.SingleFlight() is only allowed at the start of an action body")
	default:
		return nil, p.diag(call.Pos(), "SPEC002", "unsupported receiver method s.%s", method)
	}
}

func (p *specParser) parseMutatorStmt(call *ast.CallExpr, actx *actionCtx) (*StmtIR, error) {
	sel, ok := callFunSelector(call)
	if !ok {
		return nil, p.diag(call.Pos(), "SPEC002", "unsupported actorspec mutator call")
	}
	name := sel.Sel.Name
	line, col := p.lineCol(call.Pos())
	switch name {
	case "SetAdd", "SetDel":
		if len(call.Args) != 2 {
			return nil, p.diag(call.Pos(), "SPEC002", "actorspec.%s expects 2 arguments", name)
		}
		field, err := p.parseCtrlPtrArg(call.Args[0], actx)
		if err != nil {
			return nil, err
		}
		item, err := p.parseExpr(call.Args[1], actx)
		if err != nil {
			return nil, err
		}
		kind := StmtSetAdd
		if name == "SetDel" {
			kind = StmtSetDel
		}
		return &StmtIR{Kind: kind, TargetField: field, Expr: &item, Line: line, Col: col}, nil
	case "MapSet":
		if len(call.Args) != 3 {
			return nil, p.diag(call.Pos(), "SPEC002", "actorspec.MapSet expects 3 arguments")
		}
		field, err := p.parseCtrlPtrArg(call.Args[0], actx)
		if err != nil {
			return nil, err
		}
		key, err := p.parseExpr(call.Args[1], actx)
		if err != nil {
			return nil, err
		}
		val, err := p.parseExpr(call.Args[2], actx)
		if err != nil {
			return nil, err
		}
		return &StmtIR{Kind: StmtMapSet, TargetField: field, KeyExpr: &key, Expr: &val, Line: line, Col: col}, nil
	default:
		return nil, p.diag(call.Pos(), "SPEC002", "unsupported actorspec mutator %q", name)
	}
}

func (p *specParser) parseCtrlPtrArg(arg ast.Expr, actx *actionCtx) (string, error) {
	unary, ok := arg.(*ast.UnaryExpr)
	if !ok || unary.Op != token.AND {
		return "", p.diag(arg.Pos(), "SPEC002", "mutator first argument must be &s.ctrl.<field>")
	}
	field, ok := parseCtrlFieldSel(unary.X, actx.recv)
	if !ok {
		return "", p.diag(arg.Pos(), "SPEC002", "mutator first argument must be &s.ctrl.<field>")
	}
	if _, exists := p.ctrlFieldType[field]; !exists {
		return "", p.diag(arg.Pos(), "SPEC002", "unknown control field %q", field)
	}
	return field, nil
}

func (p *specParser) parseEmitStmt(call *ast.CallExpr, actx *actionCtx) (*StmtIR, error) {
	line, col := p.lineCol(call.Pos())
	if len(call.Args) < 4 {
		return nil, p.diag(call.Pos(), "SPEC005", "s.Emit expects boundary, targetActor, targetID, targetMethod and key/value pairs")
	}
	boundary, ok := stringLiteral(call.Args[0])
	if !ok {
		return nil, p.diag(call.Args[0].Pos(), "SPEC005", "s.Emit boundary must be a string literal")
	}
	actor, ok := stringLiteral(call.Args[1])
	if !ok {
		return nil, p.diag(call.Args[1].Pos(), "SPEC005", "s.Emit targetActor must be a string literal")
	}
	idExpr, err := p.parseExpr(call.Args[2], actx)
	if err != nil {
		return nil, err
	}
	method, ok := stringLiteral(call.Args[3])
	if !ok {
		return nil, p.diag(call.Args[3].Pos(), "SPEC005", "s.Emit targetMethod must be a string literal")
	}
	rest := call.Args[4:]
	if len(rest)%2 != 0 {
		return nil, p.diag(call.Pos(), "SPEC005", "s.Emit key/value arguments must be even, got %d trailing arguments", len(rest))
	}
	payload := make([]EmitKV, 0, len(rest)/2)
	for i := 0; i < len(rest); i += 2 {
		key, ok := stringLiteral(rest[i])
		if !ok || key == "" {
			return nil, p.diag(rest[i].Pos(), "SPEC005", "s.Emit payload key must be a non-empty string literal")
		}
		val, err := p.parseExpr(rest[i+1], actx)
		if err != nil {
			return nil, err
		}
		payload = append(payload, EmitKV{Key: key, Val: val})
	}
	return &StmtIR{
		Kind:         StmtEmit,
		EmitBoundary: boundary,
		EmitActor:    actor,
		EmitIDExpr:   &idExpr,
		EmitMethod:   method,
		EmitPayload:  payload,
		Line:         line,
		Col:          col,
	}, nil
}

func (p *specParser) parseWakeStmt(call *ast.CallExpr, actx *actionCtx) (*StmtIR, error) {
	line, col := p.lineCol(call.Pos())
	if len(call.Args) != 2 {
		return nil, p.diag(call.Pos(), "SPEC002", "s.WakeSelf expects targetMethod and reason string literals")
	}
	target, ok := stringLiteral(call.Args[0])
	if !ok {
		return nil, p.diag(call.Args[0].Pos(), "SPEC002", "s.WakeSelf targetMethod must be a string literal")
	}
	reason, ok := stringLiteral(call.Args[1])
	if !ok {
		return nil, p.diag(call.Args[1].Pos(), "SPEC002", "s.WakeSelf reason must be a string literal")
	}
	return &StmtIR{Kind: StmtWakeSelf, TargetMethod: target, WakeReason: reason, Line: line, Col: col}, nil
}

func (p *specParser) parseScheduleStmt(call *ast.CallExpr, actx *actionCtx) (*StmtIR, error) {
	line, col := p.lineCol(call.Pos())
	if len(call.Args) != 2 {
		return nil, p.diag(call.Pos(), "SPEC002", "s.ScheduleReminder expects name and ttl arguments")
	}
	name, ok := stringLiteral(call.Args[0])
	if !ok {
		return nil, p.diag(call.Args[0].Pos(), "SPEC002", "s.ScheduleReminder name must be a string literal")
	}
	ttl, err := p.parseExpr(call.Args[1], actx)
	if err != nil {
		return nil, err
	}
	return &StmtIR{Kind: StmtScheduleReminder, ReminderName: name, Expr: &ttl, Line: line, Col: col}, nil
}

func (p *specParser) parseCancelStmt(call *ast.CallExpr, actx *actionCtx) (*StmtIR, error) {
	_ = actx
	line, col := p.lineCol(call.Pos())
	if len(call.Args) != 1 {
		return nil, p.diag(call.Pos(), "SPEC002", "s.CancelReminder expects one name argument")
	}
	name, ok := stringLiteral(call.Args[0])
	if !ok {
		return nil, p.diag(call.Args[0].Pos(), "SPEC002", "s.CancelReminder name must be a string literal")
	}
	return &StmtIR{Kind: StmtCancelReminder, ReminderName: name, Line: line, Col: col}, nil
}

func (p *specParser) parseIfStmt(is *ast.IfStmt, actx *actionCtx) (*StmtIR, error) {
	if is.Init != nil {
		return nil, p.diag(is.Init.Pos(), "SPEC002", "if init statements are not supported")
	}
	cond, err := p.parseExpr(is.Cond, actx)
	if err != nil {
		return nil, err
	}
	thenStmts, err := p.parseStmtList(is.Body.List, actx)
	if err != nil {
		return nil, err
	}
	var elseStmts []StmtIR
	if is.Else != nil {
		switch e := is.Else.(type) {
		case *ast.BlockStmt:
			elseStmts, err = p.parseStmtList(e.List, actx)
		case *ast.IfStmt:
			nested, nestedErr := p.parseIfStmt(e, actx)
			if nestedErr != nil {
				return nil, nestedErr
			}
			elseStmts = []StmtIR{*nested}
		default:
			return nil, p.diag(is.Else.Pos(), "SPEC002", "unsupported else clause")
		}
		if err != nil {
			return nil, err
		}
	}
	line, col := p.lineCol(is.Pos())
	return &StmtIR{Kind: StmtIf, Expr: &cond, ThenStmts: thenStmts, ElseStmts: elseStmts, Line: line, Col: col}, nil
}

func (p *specParser) parseStmtList(stmts []ast.Stmt, actx *actionCtx) ([]StmtIR, error) {
	out := make([]StmtIR, 0, len(stmts))
	for _, stmt := range stmts {
		parsed, err := p.parseStmt(stmt, actx, true)
		if err != nil {
			return nil, err
		}
		if parsed != nil {
			out = append(out, *parsed)
		}
	}
	return out, nil
}

func (p *specParser) parseSwitchStmt(sw *ast.SwitchStmt, actx *actionCtx) (*StmtIR, error) {
	if sw.Init != nil {
		return nil, p.diag(sw.Init.Pos(), "SPEC002", "switch init statements are not supported")
	}
	if sw.Tag == nil {
		return nil, p.diag(sw.Pos(), "SPEC002", "bare switch is not supported; use switch actorspec.Eval(s.dom.Method(...))")
	}
	tagCall, ok := sw.Tag.(*ast.CallExpr)
	if !ok || !p.isActorspecCall(tagCall, "Eval") {
		return nil, p.diag(sw.Tag.Pos(), "SPEC002", "switch tag must be actorspec.Eval(s.dom.Method(...))")
	}
	if len(tagCall.Args) != 1 {
		return nil, p.diag(tagCall.Pos(), "SPEC002", "actorspec.Eval switch expects one domain call argument")
	}
	domCall, ok := unwrapParens(tagCall.Args[0]).(*ast.CallExpr)
	if !ok {
		return nil, p.diag(tagCall.Args[0].Pos(), "SPEC002", "actorspec.Eval argument must be s.dom.Method(...)")
	}
	domMethod, ok := domCallMethod(domCall, actx.recv)
	if !ok {
		return nil, p.diag(domCall.Pos(), "SPEC002", "actorspec.Eval argument must be s.dom.Method(...)")
	}
	domArgs, err := p.parseExprList(domCall.Args, actx)
	if err != nil {
		return nil, err
	}
	if len(domArgs) != 1 || !isWholeReqArg(domCall.Args[0], actx) {
		return nil, p.diag(domCall.Pos(), "SPEC002", "domain call in actorspec.Eval must pass exactly the action request parameter")
	}
	outcome := p.switchOutcomeType(domCall, tagCall, domMethod)
	cases, err := p.parseSwitchCases(sw.Body, actx, outcome)
	if err != nil {
		return nil, err
	}
	line, col := p.lineCol(sw.Pos())
	argExpr := domArgs[0]
	return &StmtIR{Kind: StmtDomainEvalSwitch, Expr: &argExpr, DomainMethod: domMethod, OutcomeType: outcome, Cases: cases, Line: line, Col: col}, nil
}

func (p *specParser) switchOutcomeType(domCall, tagCall *ast.CallExpr, method string) string {
	if p.info != nil {
		if name := namedTypeName(p.info.TypeOf(domCall)); name != "" {
			return name
		}
		if name := namedTypeName(p.info.TypeOf(tagCall)); name != "" {
			return name
		}
	}
	return p.domainOutcome[method]
}

func namedTypeName(t types.Type) string {
	if t == nil {
		return ""
	}
	if n, ok := types.Unalias(t).(*types.Named); ok {
		return n.Obj().Name()
	}
	return ""
}

func (p *specParser) parseSwitchCases(body *ast.BlockStmt, actx *actionCtx, outcome string) ([]BranchCaseIR, error) {
	var cases []BranchCaseIR
	for _, stmt := range body.List {
		cc, ok := stmt.(*ast.CaseClause)
		if !ok {
			return nil, p.diag(stmt.Pos(), "SPEC002", "unsupported statement in Eval switch: %T", stmt)
		}
		if len(cc.List) == 0 {
			return nil, p.diag(cc.Pos(), "SPEC003", "default clause is forbidden; enumerate all %s values", outcome)
		}
		for _, ce := range cc.List {
			ident, ok := unwrapParens(ce).(*ast.Ident)
			if !ok {
				return nil, p.diag(ce.Pos(), "SPEC003", "case label must be an outcome constant identifier")
			}
			constName, literal, ok := p.resolveOutcomeCase(ident, outcome)
			if !ok {
				return nil, p.diag(ce.Pos(), "SPEC003", "case %q is not a constant of %s", ident.Name, outcome)
			}
			branch, err := p.parseBranchBody(cc.Body, actx, constName, literal, cc)
			if err != nil {
				return nil, err
			}
			cases = append(cases, branch)
		}
	}
	return cases, nil
}

func (p *specParser) resolveOutcomeCase(ident *ast.Ident, outcome string) (string, string, bool) {
	if p.info != nil {
		obj, ok := p.info.Uses[ident].(*types.Const)
		if !ok || obj == nil {
			return "", "", false
		}
		entry, ok := p.enumConstObjs[obj]
		if !ok || (outcome != "" && entry.EnumName != outcome) {
			return "", "", false
		}
		return obj.Name(), entry.Literal, true
	}
	info, exists := p.enumConsts[ident.Name]
	if !exists || (outcome != "" && info.EnumName != outcome) {
		return "", "", false
	}
	return ident.Name, info.Literal, true
}

func (p *specParser) parseBranchBody(body []ast.Stmt, actx *actionCtx, constName, literal string, cc *ast.CaseClause) (BranchCaseIR, error) {
	idx := 0
	var requires []ExprIR
	for idx < len(body) {
		es, ok := body[idx].(*ast.ExprStmt)
		if !ok {
			break
		}
		call, ok := es.X.(*ast.CallExpr)
		if !ok || !isRecvCall(call, actx.recv, "BranchRequire") {
			break
		}
		if len(call.Args) != 1 {
			return BranchCaseIR{}, p.diag(call.Pos(), "SPEC002", "s.BranchRequire expects one boolean argument")
		}
		cond, err := p.parseExpr(call.Args[0], actx)
		if err != nil {
			return BranchCaseIR{}, err
		}
		requires = append(requires, cond)
		idx++
	}
	stmts, err := p.parseStmtList(body[idx:], actx)
	if err != nil {
		return BranchCaseIR{}, err
	}
	line, _ := p.lineCol(cc.Pos())
	return BranchCaseIR{OutcomeConst: constName, OutcomeLiteral: literal, BranchRequires: requires, Stmts: stmts, Line: line}, nil
}

func (p *specParser) parseReturnStmt(rs *ast.ReturnStmt, actx *actionCtx) (*StmtIR, error) {
	line, col := p.lineCol(rs.Pos())
	if actx.act != nil && actx.act.Query {
		return p.parseQueryReturn(rs, actx, line, col)
	}
	if len(rs.Results) != 1 {
		return nil, p.diag(rs.Pos(), "SPEC002", "return must have exactly one value")
	}
	expr, err := p.parseExpr(rs.Results[0], actx)
	if err != nil {
		return nil, err
	}
	return &StmtIR{Kind: StmtReturn, Expr: &expr, Line: line, Col: col}, nil
}

func (p *specParser) parseQueryReturn(rs *ast.ReturnStmt, actx *actionCtx, line, col int) (*StmtIR, error) {
	if len(rs.Results) != 1 {
		return nil, p.diag(rs.Pos(), "SPEC002", "query return must have exactly one value")
	}
	if call, ok := unwrapParens(rs.Results[0]).(*ast.CallExpr); ok {
		if method, isDom := domCallMethod(call, actx.recv); isDom {
			args, err := p.parseExprList(call.Args, actx)
			if err != nil {
				return nil, err
			}
			if len(args) != 1 || !isWholeReqArg(call.Args[0], actx) {
				return nil, p.diag(call.Pos(), "SPEC002", "query domain call must pass exactly the action request parameter")
			}
			actx.act.QueryMethod = method
			argExpr := args[0]
			return &StmtIR{Kind: StmtReturn, Expr: &argExpr, Line: line, Col: col}, nil
		}
	}
	expr, err := p.parseExpr(rs.Results[0], actx)
	if err != nil {
		return nil, err
	}
	return &StmtIR{Kind: StmtReturn, Expr: &expr, Line: line, Col: col}, nil
}

func isWholeReqArg(arg ast.Expr, actx *actionCtx) bool {
	id, ok := unwrapParens(arg).(*ast.Ident)
	return ok && actx.reqParam != "" && id.Name == actx.reqParam
}

func (p *specParser) parseInvariant(fn *ast.FuncDecl, name string) (InvariantIR, error) {
	line, _ := p.lineCol(fn.Pos())
	actx := newActionCtx(nil, receiverName(fn), "")
	ret, err := singleReturn(fn, p)
	if err != nil {
		return InvariantIR{}, err
	}
	body, err := p.parseExpr(ret.Results[0], actx)
	if err != nil {
		return InvariantIR{}, err
	}
	return InvariantIR{Name: name, Body: body, Line: line}, nil
}

func (p *specParser) parseLiveness(fn *ast.FuncDecl, name string) (LivenessIR, error) {
	line, _ := p.lineCol(fn.Pos())
	actx := newActionCtx(nil, receiverName(fn), "")
	ret, err := singleReturn(fn, p)
	if err != nil {
		return LivenessIR{}, err
	}
	call := unwrapParenCall(ret.Results[0])
	if call == nil || !p.isActorspecCall(call, "Implies") || len(call.Args) != 2 {
		return LivenessIR{}, p.diag(ret.Results[0].Pos(), "SPEC002", "liveness body must be return actorspec.Implies(premise, target)")
	}
	premise, err := p.parseExpr(call.Args[0], actx)
	if err != nil {
		return LivenessIR{}, err
	}
	target, err := p.parseExpr(call.Args[1], actx)
	if err != nil {
		return LivenessIR{}, err
	}
	return LivenessIR{Name: name, Premise: premise, Target: target, Line: line}, nil
}

func singleReturn(fn *ast.FuncDecl, p *specParser) (*ast.ReturnStmt, error) {
	if fn.Body == nil || len(fn.Body.List) != 1 {
		return nil, p.diag(fn.Pos(), "SPEC002", "formal method body must contain a single return statement")
	}
	ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return nil, p.diag(fn.Body.List[0].Pos(), "SPEC002", "formal method body must contain a single return statement")
	}
	return ret, nil
}

func unwrapParenCall(e ast.Expr) *ast.CallExpr {
	for {
		if pe, ok := e.(*ast.ParenExpr); ok {
			e = pe.X
			continue
		}
		call, _ := e.(*ast.CallExpr)
		return call
	}
}

func (p *specParser) checkQueryReadOnly(actx *actionCtx, body *ast.BlockStmt) error {
	var firstErr error
	ast.Inspect(body, func(n ast.Node) bool {
		if firstErr != nil {
			return false
		}
		switch x := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				if exprTouchesCtrl(lhs, actx.recv) {
					firstErr = p.diag(x.Pos(), "SPEC004", "query action must not modify s.ctrl")
					return false
				}
			}
		case *ast.IncDecStmt:
			if exprTouchesCtrl(x.X, actx.recv) {
				firstErr = p.diag(x.Pos(), "SPEC004", "query action must not modify s.ctrl")
				return false
			}
		case *ast.CallExpr:
			if names, isForbidden := p.forbiddenQueryCall(x, actx.recv); isForbidden {
				firstErr = p.diag(x.Pos(), "SPEC004", "query action must not call %s", names)
				return false
			}
		}
		return firstErr == nil
	})
	return firstErr
}

func (p *specParser) forbiddenQueryCall(call *ast.CallExpr, recv string) (string, bool) {
	for _, name := range []string{"Emit", "WakeSelf", "ScheduleReminder", "CancelReminder"} {
		if isRecvCall(call, recv, name) {
			return "s." + name, true
		}
	}
	if method, _, isFx := isFxCallExpr(call, recv); isFx {
		return "s.fx." + method, true
	}
	for _, name := range []string{"SetAdd", "SetDel", "MapSet"} {
		if p.isActorspecCall(call, name) {
			return "actorspec." + name, true
		}
	}
	return "", false
}

func exprTouchesCtrl(e ast.Expr, recv string) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if _, isField := parseCtrlFieldSel(sel, recv); isField {
			found = true
			return false
		}
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == recv && sel.Sel.Name == "ctrl" {
			found = true
			return false
		}
		return true
	})
	return found
}

func (p *specParser) parseExpr(e ast.Expr, actx *actionCtx) (ExprIR, error) {
	line, col := p.lineCol(e.Pos())
	if p.isDurationExpr(e) {
		if err := p.validateDurationExpr(e, actx); err != nil {
			return ExprIR{}, err
		}
		return ExprIR{Kind: ExprDuration, GoType: "time.Duration", RawGo: p.exprText(e), Line: line, Col: col}, nil
	}
	switch x := e.(type) {
	case *ast.BasicLit:
		return p.parseBasicLit(x, line, col)
	case *ast.Ident:
		return p.parseIdent(x, actx, line, col)
	case *ast.ParenExpr:
		return p.parseExpr(x.X, actx)
	case *ast.UnaryExpr:
		return p.parseUnaryExpr(x, actx, line, col)
	case *ast.BinaryExpr:
		return p.parseBinaryExpr(x, actx, line, col)
	case *ast.SelectorExpr:
		return p.parseSelectorExpr(x, actx, line, col)
	case *ast.CallExpr:
		return p.parseCallExpr(x, actx, line, col)
	case *ast.CompositeLit:
		return p.parseCompositeLit(x, actx, line, col)
	case *ast.FuncLit:
		return ExprIR{}, p.diag(x.Pos(), "SPEC002", "function literals are forbidden in actor specs")
	default:
		return ExprIR{}, p.diag(e.Pos(), "SPEC002", "unsupported expression %T in actor spec", e)
	}
}

func (p *specParser) isDurationExpr(e ast.Expr) bool {
	if p.info == nil {
		return false
	}
	t := p.info.TypeOf(e)
	if t == nil {
		return false
	}
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Pkg().Path() == "time" && named.Obj().Name() == "Duration"
}

func (p *specParser) validateDurationExpr(e ast.Expr, actx *actionCtx) error {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.INT {
			return p.diag(x.Pos(), "SPEC002", "duration expression only allows integer literals and time units")
		}
		return nil
	case *ast.ParenExpr:
		return p.validateDurationExpr(x.X, actx)
	case *ast.UnaryExpr:
		if x.Op != token.ADD && x.Op != token.SUB {
			return p.diag(x.Pos(), "SPEC002", "unsupported unary operator %s in duration expression", x.Op)
		}
		return p.validateDurationExpr(x.X, actx)
	case *ast.BinaryExpr:
		switch x.Op {
		case token.ADD, token.SUB, token.MUL, token.QUO:
		default:
			return p.diag(x.Pos(), "SPEC002", "unsupported binary operator %s in duration expression", x.Op)
		}
		if err := p.validateDurationExpr(x.X, actx); err != nil {
			return err
		}
		return p.validateDurationExpr(x.Y, actx)
	case *ast.Ident:
		if _, _, ok := p.lookupLocalVar(x, actx); ok {
			return nil
		}
		return p.diag(x.Pos(), "SPEC002", "unknown identifier %q in duration expression", x.Name)
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok && p.isTimeQual(id.Name) && isTimeUnitConst(x.Sel.Name) {
			return nil
		}
		if _, ok := parseCtrlFieldSel(x, actx.recv); ok {
			return nil
		}
		if id, ok := x.X.(*ast.Ident); ok && actx.reqParam != "" && id.Name == actx.reqParam {
			return nil
		}
		return p.diag(x.Pos(), "SPEC002", "unsupported selector in duration expression")
	case *ast.CallExpr:
		base, _ := genericCallBase(x.Fun)
		if sel, ok := callFunSelector(x); ok && sel == base {
			if id, ok := sel.X.(*ast.Ident); ok && p.isTimeQual(id.Name) && sel.Sel.Name == "Duration" && len(x.Args) == 1 {
				return p.validateDurationExpr(x.Args[0], actx)
			}
		}
		return p.diag(x.Pos(), "SPEC002", "function call is not allowed in duration expression")
	default:
		return p.diag(e.Pos(), "SPEC002", "unsupported expression %T in duration expression", e)
	}
}

func (p *specParser) isTimeQual(name string) bool {
	if name == "time" {
		return true
	}
	return p.ir != nil && p.ir.Imports[name] == "time"
}

func isTimeUnitConst(name string) bool {
	switch name {
	case "Nanosecond", "Microsecond", "Millisecond", "Second", "Minute", "Hour":
		return true
	}
	return false
}

func (p *specParser) parseBasicLit(x *ast.BasicLit, line, col int) (ExprIR, error) {
	switch x.Kind {
	case token.STRING:
		v, err := strconv.Unquote(x.Value)
		if err != nil {
			return ExprIR{}, p.diag(x.Pos(), "SPEC002", "invalid string literal: %v", err)
		}
		return ExprIR{Kind: ExprLitString, StrVal: v, GoType: "string", Line: line, Col: col}, nil
	case token.INT:
		v, err := strconv.ParseInt(x.Value, 0, 64)
		if err != nil {
			return ExprIR{}, p.diag(x.Pos(), "SPEC002", "invalid integer literal %q", x.Value)
		}
		return ExprIR{Kind: ExprLitInt, IntVal: v, GoType: p.exprGoType(x), Line: line, Col: col}, nil
	default:
		return ExprIR{}, p.diag(x.Pos(), "SPEC002", "unsupported literal kind %s in actor spec", x.Kind)
	}
}

func (p *specParser) parseIdent(x *ast.Ident, actx *actionCtx, line, col int) (ExprIR, error) {
	switch x.Name {
	case "nil":
		return ExprIR{}, p.diag(x.Pos(), "SPEC002", "nil is only allowed in err == nil or err != nil for an EffectsCall error")
	case "true", "false":
		return ExprIR{Kind: ExprLitBool, BoolVal: x.Name == "true", GoType: "bool", Line: line, Col: col}, nil
	}
	if obj := p.identObject(x); obj != nil {
		if c, ok := obj.(*types.Const); ok {
			enumName := namedTypeName(c.Type())
			if enumName != "" && p.enums[enumName] != nil {
				lit := ""
				if v := c.Val(); v != nil && v.Kind() == constant.String {
					lit = constant.StringVal(v)
				}
				return ExprIR{Kind: ExprEnumConst, Ident: x.Name, StrVal: lit, GoType: enumName, Line: line, Col: col}, nil
			}
			return ExprIR{}, p.diag(x.Pos(), "SPEC002", "constant %q is not a declared enum value", x.Name)
		}
		if typ, _, ok := p.lookupLocalVar(x, actx); ok {
			return ExprIR{Kind: ExprLocalVar, Ident: x.Name, GoType: typ, Line: line, Col: col}, nil
		}
		if actx.reqParam != "" && x.Name == actx.reqParam {
			reqType := ""
			if actx.act != nil {
				reqType = actx.act.ReqType
			}
			return ExprIR{Kind: ExprReqField, Ident: "", GoType: reqType, Line: line, Col: col}, nil
		}
		return ExprIR{}, p.diag(x.Pos(), "SPEC002", "unknown identifier %q in actor spec expression", x.Name)
	}
	if info, ok := p.enumConsts[x.Name]; ok {
		return ExprIR{Kind: ExprEnumConst, Ident: x.Name, StrVal: info.Literal, GoType: info.EnumName, Line: line, Col: col}, nil
	}
	if typ, ok := actx.localVars[x.Name]; ok {
		return ExprIR{Kind: ExprLocalVar, Ident: x.Name, GoType: typ, Line: line, Col: col}, nil
	}
	if actx.reqParam != "" && x.Name == actx.reqParam {
		reqType := ""
		if actx.act != nil {
			reqType = actx.act.ReqType
		}
		return ExprIR{Kind: ExprReqField, Ident: "", GoType: reqType, Line: line, Col: col}, nil
	}
	return ExprIR{}, p.diag(x.Pos(), "SPEC002", "unknown identifier %q in actor spec expression", x.Name)
}

func (p *specParser) identObject(id *ast.Ident) types.Object {
	if p.info == nil || id == nil {
		return nil
	}
	if obj := p.info.Uses[id]; obj != nil {
		return obj
	}
	return p.info.Defs[id]
}

func (p *specParser) lookupLocalVar(id *ast.Ident, actx *actionCtx) (string, types.Object, bool) {
	if obj := p.identObject(id); obj != nil {
		if typ, ok := actx.localObjs[obj]; ok {
			return typ, obj, true
		}
		if _, isVar := obj.(*types.Var); isVar {
			return "", nil, false
		}
		return "", nil, false
	}
	typ, ok := actx.localVars[id.Name]
	return typ, nil, ok
}

func (p *specParser) parseUnaryExpr(x *ast.UnaryExpr, actx *actionCtx, line, col int) (ExprIR, error) {
	if x.Op == token.AND {
		return ExprIR{}, p.diag(x.Pos(), "SPEC002", "address-of is only allowed as the control field argument of SetAdd/SetDel/MapSet")
	}
	if x.Op != token.NOT {
		return ExprIR{}, p.diag(x.Pos(), "SPEC002", "unsupported unary operator %s", x.Op)
	}
	operand, err := p.parseExpr(x.X, actx)
	if err != nil {
		return ExprIR{}, err
	}
	return ExprIR{Kind: ExprUnary, Op: "!", Args: []ExprIR{operand}, GoType: "bool", Line: line, Col: col}, nil
}

func (p *specParser) parseBinaryExpr(x *ast.BinaryExpr, actx *actionCtx, line, col int) (ExprIR, error) {
	op, ok := binaryOpString(x.Op)
	if !ok {
		return ExprIR{}, p.diag(x.Pos(), "SPEC002", "unsupported binary operator %s", x.Op)
	}
	if isNilIdent(x.X) || isNilIdent(x.Y) {
		return p.parseNilCompare(x, op, actx, line, col)
	}
	left, err := p.parseExpr(x.X, actx)
	if err != nil {
		return ExprIR{}, err
	}
	right, err := p.parseExpr(x.Y, actx)
	if err != nil {
		return ExprIR{}, err
	}
	return ExprIR{Kind: ExprBinary, Op: op, Args: []ExprIR{left, right}, GoType: p.exprGoType(x), Line: line, Col: col}, nil
}

func binaryOpString(op token.Token) (string, bool) {
	switch op {
	case token.EQL:
		return "==", true
	case token.NEQ:
		return "!=", true
	case token.LSS:
		return "<", true
	case token.LEQ:
		return "<=", true
	case token.GTR:
		return ">", true
	case token.GEQ:
		return ">=", true
	case token.ADD:
		return "+", true
	case token.SUB:
		return "-", true
	case token.LAND:
		return "&&", true
	case token.LOR:
		return "||", true
	}
	return "", false
}

func unwrapParens(e ast.Expr) ast.Expr {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			return e
		}
		e = p.X
	}
}

func isNilIdent(e ast.Expr) bool {
	id, ok := unwrapParens(e).(*ast.Ident)
	return ok && id.Name == "nil"
}

func (p *specParser) parseNilCompare(x *ast.BinaryExpr, op string, actx *actionCtx, line, col int) (ExprIR, error) {
	if x.Op != token.EQL && x.Op != token.NEQ {
		return ExprIR{}, p.diag(x.Pos(), "SPEC002", "nil is only allowed in err == nil or err != nil")
	}
	var errSide ast.Expr
	if isNilIdent(x.X) {
		errSide = x.Y
	} else {
		errSide = x.X
	}
	errSide = unwrapParens(errSide)
	id, ok := errSide.(*ast.Ident)
	if !ok || !p.isEffectsErrIdent(id, actx) {
		return ExprIR{}, p.diag(x.Pos(), "SPEC002", "nil comparison is only allowed against an EffectsCall error variable")
	}
	errExpr, err := p.parseExpr(errSide, actx)
	if err != nil {
		return ExprIR{}, err
	}
	nilExpr := ExprIR{Kind: ExprLitNil, Line: line, Col: col}
	left, right := errExpr, nilExpr
	if isNilIdent(x.X) {
		left, right = nilExpr, errExpr
	}
	return ExprIR{Kind: ExprBinary, Op: op, Args: []ExprIR{left, right}, GoType: "bool", Line: line, Col: col}, nil
}

func (p *specParser) isEffectsErrIdent(id *ast.Ident, actx *actionCtx) bool {
	if p.info != nil {
		if obj := p.identObject(id); obj != nil {
			return actx.errObjects[obj]
		}
	}
	return actx.errLocals[id.Name]
}

func (p *specParser) parseSelectorExpr(x *ast.SelectorExpr, actx *actionCtx, line, col int) (ExprIR, error) {
	if field, ok := parseCtrlFieldSel(x, actx.recv); ok {
		typ, exists := p.ctrlFieldType[field]
		if !exists {
			return ExprIR{}, p.diag(x.Pos(), "SPEC002", "unknown control field %q", field)
		}
		return ExprIR{Kind: ExprCtrlField, Ident: field, GoType: typ, Line: line, Col: col}, nil
	}
	if id, ok := x.X.(*ast.Ident); ok && actx.reqParam != "" && id.Name == actx.reqParam {
		return ExprIR{Kind: ExprReqField, Ident: x.Sel.Name, GoType: p.exprGoType(x), Line: line, Col: col}, nil
	}
	return ExprIR{}, p.diag(x.Pos(), "SPEC002", "unsupported selector expression %s", p.exprText(x))
}

func (p *specParser) parseCallExpr(call *ast.CallExpr, actx *actionCtx, line, col int) (ExprIR, error) {
	base, typeArgs := genericCallBase(call.Fun)
	if sel, ok := base.(*ast.SelectorExpr); ok {
		if p.isActorspecSel(sel, "DomainResp") {
			if len(typeArgs) != 1 || len(call.Args) != 0 {
				return ExprIR{}, p.diag(call.Pos(), "SPEC002", "actorspec.DomainResp expects one type argument and no value arguments")
			}
			typeName := p.exprText(typeArgs[0])
			return ExprIR{Kind: ExprCallBuiltin, Builtin: "DomainResp", Ident: typeName, GoType: typeName, Line: line, Col: col}, nil
		}
		if p.isActorspecSel(sel, "") {
			return p.parseActorspecCall(call, sel.Sel.Name, actx, line, col)
		}
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == actx.recv {
			return ExprIR{}, p.diag(call.Pos(), "SPEC002", "receiver call s.%s is not allowed in an expression", sel.Sel.Name)
		}
	}
	if id, ok := base.(*ast.Ident); ok {
		if id.Name == "panic" {
			return ExprIR{}, p.diag(call.Pos(), "SPEC002", "panic is forbidden in actor specs")
		}
		return ExprIR{}, p.diag(call.Pos(), "SPEC002", "call to %q is not in actorspec whitelist", id.Name)
	}
	return ExprIR{}, p.diag(call.Pos(), "SPEC002", "external function call %s is not allowed in actor spec", p.exprText(call.Fun))
}

func genericCallBase(fun ast.Expr) (ast.Expr, []ast.Expr) {
	var typeArgs []ast.Expr
	for {
		switch f := fun.(type) {
		case *ast.ParenExpr:
			fun = f.X
		case *ast.IndexExpr:
			if len(typeArgs) == 0 {
				typeArgs = []ast.Expr{f.Index}
			}
			fun = f.X
		case *ast.IndexListExpr:
			if len(typeArgs) == 0 {
				typeArgs = f.Indices
			}
			fun = f.X
		default:
			return fun, typeArgs
		}
	}
}

func callFunSelector(call *ast.CallExpr) (*ast.SelectorExpr, bool) {
	base, _ := genericCallBase(call.Fun)
	sel, ok := base.(*ast.SelectorExpr)
	return sel, ok
}

func (p *specParser) isActorspecSel(sel *ast.SelectorExpr, name string) bool {
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Name != p.actorspecQual {
		return false
	}
	return name == "" || sel.Sel.Name == name
}

func (p *specParser) parseActorspecCall(call *ast.CallExpr, name string, actx *actionCtx, line, col int) (ExprIR, error) {
	switch name {
	case "SetAdd", "SetDel", "MapSet":
		return ExprIR{}, p.diag(call.Pos(), "SPEC002", "actorspec.%s mutator must be used as a statement", name)
	case "Eval":
		return ExprIR{}, p.diag(call.Pos(), "SPEC002", "actorspec.Eval is only allowed as a switch tag")
	case "SetHas", "SetLen", "SetPeek", "SeqLen", "SeqHas", "SeqHead", "SeqTail", "SeqAppend",
		"SeqPrepend", "SeqRemove", "MapGet", "PinID", "Implies", "OutboxEmpty":
		args, err := p.parseExprList(call.Args, actx)
		if err != nil {
			return ExprIR{}, err
		}
		return ExprIR{Kind: ExprCallBuiltin, Builtin: name, Args: args, GoType: p.exprGoType(call), Line: line, Col: col}, nil
	default:
		return ExprIR{}, p.diag(call.Pos(), "SPEC002", "actorspec.%s is not in the actor spec whitelist", name)
	}
}

func (p *specParser) parseCompositeLit(x *ast.CompositeLit, actx *actionCtx, line, col int) (ExprIR, error) {
	ident, ok := x.Type.(*ast.Ident)
	if !ok {
		return ExprIR{}, p.diag(x.Pos(), "SPEC002", "composite literals must use a local struct type")
	}
	fields := map[string]ExprIR{}
	order := make([]string, 0, len(x.Elts))
	for _, elt := range x.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			return ExprIR{}, p.diag(elt.Pos(), "SPEC002", "composite literals must use field: value form")
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			return ExprIR{}, p.diag(kv.Key.Pos(), "SPEC002", "composite literal field key must be an identifier")
		}
		val, err := p.parseExpr(kv.Value, actx)
		if err != nil {
			return ExprIR{}, err
		}
		fields[key.Name] = val
		order = append(order, key.Name)
	}
	return ExprIR{Kind: ExprComposite, Ident: ident.Name, GoType: ident.Name, Fields: fields, FieldOrder: order, Line: line, Col: col}, nil
}

// ---- AST helper utilities ----

func isRecvCall(call *ast.CallExpr, recv, method string) bool {
	sel, ok := callFunSelector(call)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == recv && sel.Sel.Name == method
}

func (p *specParser) isActorspecCall(call *ast.CallExpr, name string) bool {
	sel, ok := callFunSelector(call)
	if !ok {
		return false
	}
	return p.isActorspecSel(sel, name)
}

func domCallMethod(call *ast.CallExpr, recv string) (string, bool) {
	sel, ok := callFunSelector(call)
	if !ok {
		return "", false
	}
	inner, ok := sel.X.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	id, ok := inner.X.(*ast.Ident)
	if !ok || id.Name != recv || inner.Sel.Name != "dom" {
		return "", false
	}
	return sel.Sel.Name, true
}

func isFxCallExpr(e ast.Expr, recv string) (string, *ast.CallExpr, bool) {
	call, ok := unwrapParens(e).(*ast.CallExpr)
	if !ok {
		return "", nil, false
	}
	sel, ok := callFunSelector(call)
	if !ok {
		return "", nil, false
	}
	inner, ok := sel.X.(*ast.SelectorExpr)
	if !ok {
		return "", nil, false
	}
	id, ok := inner.X.(*ast.Ident)
	if !ok || id.Name != recv || inner.Sel.Name != "fx" {
		return "", nil, false
	}
	return sel.Sel.Name, call, true
}

func parseCtrlFieldSel(e ast.Expr, recv string) (string, bool) {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	inner, ok := sel.X.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	id, ok := inner.X.(*ast.Ident)
	if !ok || id.Name != recv || inner.Sel.Name != "ctrl" {
		return "", false
	}
	return sel.Sel.Name, true
}

func (p *specParser) findTypeSpec(name string) *ast.TypeSpec {
	if name == "" {
		return nil
	}
	for _, decl := range p.file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, spec := range gd.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if ok && ts.Name.Name == name {
				return ts
			}
		}
	}
	return nil
}

func exprString(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	default:
		return ""
	}
}

type fieldDirectives struct {
	defaultExpr string
	isSet       bool
	boundName   string
	keyBound    string
	valBound    string
	setOf       string
	badDomain   bool
}

func parseFieldDirectives(groups ...*ast.CommentGroup) fieldDirectives {
	var out fieldDirectives
	for _, tok := range directiveTokens(groups...) {
		switch {
		case strings.HasPrefix(tok, "erya:default="):
			out.defaultExpr = strings.TrimPrefix(tok, "erya:default=")
		case tok == "tla:set":
			out.isSet = true
		case strings.HasPrefix(tok, "tla:bound="):
			out.boundName = strings.TrimPrefix(tok, "tla:bound=")
		case strings.HasPrefix(tok, "tla:domain="):
			domain := strings.TrimPrefix(tok, "tla:domain=")
			if k, v, ok := strings.Cut(domain, "->"); ok && k != "" && v != "" {
				out.keyBound = k
				out.valBound = v
			} else {
				out.badDomain = true
			}
		case strings.HasPrefix(tok, "tla:set_of="):
			out.setOf = strings.TrimPrefix(tok, "tla:set_of=")
		}
	}
	return out
}

func directiveCommentPos(fallback token.Pos, groups ...*ast.CommentGroup) token.Pos {
	for _, cg := range groups {
		if cg == nil {
			continue
		}
		for _, c := range cg.List {
			if strings.Contains(c.Text, "erya:actor_spec") {
				return c.Pos()
			}
		}
	}
	return fallback
}

func directiveTokens(groups ...*ast.CommentGroup) []string {
	var out []string
	for _, cg := range groups {
		if cg == nil {
			continue
		}
		for _, c := range cg.List {
			text := strings.TrimSpace(c.Text)
			text = strings.TrimPrefix(text, "//")
			text = strings.TrimPrefix(text, "/*")
			text = strings.TrimSuffix(text, "*/")
			out = append(out, directiveFields(text)...)
		}
	}
	return out
}

func directiveFields(text string) []string {
	var out []string
	var cur strings.Builder
	inQuote, esc := false, false
	braceDepth := 0
	for _, r := range text {
		switch {
		case esc:
			cur.WriteRune(r)
			esc = false
		case r == '\\' && inQuote:
			cur.WriteRune(r)
			esc = true
		case r == '"':
			inQuote = !inQuote
			cur.WriteRune(r)
		case !inQuote && r == '{':
			braceDepth++
			cur.WriteRune(r)
		case !inQuote && r == '}':
			if braceDepth > 0 {
				braceDepth--
			}
			cur.WriteRune(r)
		case !inQuote && braceDepth == 0 && (r == ' ' || r == '\t' || r == '\r' || r == '\n'):
			if cur.Len() > 0 {
				out = append(out, cleanDirectiveToken(cur.String()))
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cleanDirectiveToken(cur.String()))
	}
	filtered := out[:0]
	for _, tok := range out {
		if tok != "" {
			filtered = append(filtered, tok)
		}
	}
	return filtered
}

func cleanDirectiveToken(tok string) string {
	for strings.HasPrefix(tok, "//") {
		tok = strings.TrimPrefix(tok, "//")
	}
	return strings.TrimSpace(tok)
}

func hasToken(tokens []string, want string) bool {
	for _, tok := range tokens {
		if tok == want {
			return true
		}
	}
	return false
}

func parseKVTokens(tokens []string, directive string) map[string]string {
	opts := map[string]string{}
	start := 0
	for i, tok := range tokens {
		if tok == directive {
			start = i + 1
			break
		}
	}
	for _, tok := range tokens[start:] {
		if strings.HasPrefix(tok, "//") || tok == directive {
			continue
		}
		if k, v, ok := strings.Cut(tok, "="); ok {
			opts[k] = v
		}
	}
	return opts
}
