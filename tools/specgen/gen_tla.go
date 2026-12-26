package specgen

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// TLAGenOptions configures TLA+ module emission.
type TLAGenOptions struct {
	ModuleName string
}

type tlaDomKind int

const (
	domStringSet tlaDomKind = iota
	domBool
	domInt
	domSeq
	domSet
	domMap
)

type tlaDomain struct {
	kind    tlaDomKind
	strings map[string]bool
	maxInt  int
	elem    *tlaDomain
	key     *tlaDomain
}

func newStringDomain(vals ...string) *tlaDomain {
	d := &tlaDomain{kind: domStringSet, strings: map[string]bool{}}
	for _, v := range vals {
		d.strings[v] = true
	}
	return d
}

func newBoolDomain() *tlaDomain {
	return &tlaDomain{kind: domBool}
}

func newIntDomain(maxInt int) *tlaDomain {
	if maxInt < 0 {
		maxInt = 0
	}
	return &tlaDomain{kind: domInt, maxInt: maxInt}
}

func newSeqDomain(elem *tlaDomain) *tlaDomain {
	return &tlaDomain{kind: domSeq, elem: elem}
}

func newSetDomain(elem *tlaDomain) *tlaDomain {
	return &tlaDomain{kind: domSet, elem: elem}
}

func newMapDomain(key, val *tlaDomain) *tlaDomain {
	return &tlaDomain{kind: domMap, key: key, elem: val}
}

func (d *tlaDomain) clone() *tlaDomain {
	if d == nil {
		return newStringDomain()
	}
	out := &tlaDomain{kind: d.kind, maxInt: d.maxInt}
	if d.strings != nil {
		out.strings = make(map[string]bool, len(d.strings))
		for v := range d.strings {
			out.strings[v] = true
		}
	}
	out.elem = d.elem.clone()
	out.key = d.key.clone()
	return out
}

func mergeDomainInto(dst, src *tlaDomain) bool {
	if dst == nil || src == nil || dst.kind != src.kind {
		return false
	}
	switch dst.kind {
	case domStringSet:
		if dst.strings == nil {
			dst.strings = map[string]bool{}
		}
		changed := false
		for v := range src.strings {
			if !dst.strings[v] {
				dst.strings[v] = true
				changed = true
			}
		}
		return changed
	case domInt:
		if src.maxInt > dst.maxInt {
			dst.maxInt = src.maxInt
			return true
		}
	case domSeq, domSet:
		return mergeDomainInto(dst.elem, src.elem)
	case domMap:
		keyChanged := mergeDomainInto(dst.key, src.key)
		valChanged := mergeDomainInto(dst.elem, src.elem)
		return keyChanged || valChanged
	}
	return false
}

func (d *tlaDomain) expr() string {
	if d == nil {
		return `{""}`
	}
	switch d.kind {
	case domStringSet:
		vals := make([]string, 0, len(d.strings))
		for v := range d.strings {
			vals = append(vals, tlaQuote(v))
		}
		sort.Strings(vals)
		return "{" + strings.Join(vals, ", ") + "}"
	case domBool:
		return "BOOLEAN"
	case domInt:
		return fmt.Sprintf("0..%d", d.maxInt)
	case domSeq:
		return fmt.Sprintf("Seq(%s)", d.elem.expr())
	case domSet:
		return fmt.Sprintf("SUBSET(%s)", d.elem.expr())
	case domMap:
		return fmt.Sprintf("[%s -> %s]", d.key.expr(), d.elem.expr())
	default:
		return `{""}`
	}
}

func (d *tlaDomain) defaultValue() string {
	if d == nil {
		return `""`
	}
	switch d.kind {
	case domStringSet:
		vals := sortedStringKeys(d.strings)
		if len(vals) == 0 {
			return `""`
		}
		return tlaQuote(vals[0])
	case domBool:
		return "FALSE"
	case domInt:
		return "0"
	case domSeq:
		return "<<>>"
	case domSet:
		return "{}"
	case domMap:
		return fmt.Sprintf("[k \\in %s |-> %s]", d.key.expr(), d.elem.defaultValue())
	default:
		return `""`
	}
}

func sortedStringKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for v := range m {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

type tlaVar struct {
	name    string
	domain  *tlaDomain
	init    string
	reqName string
}

type tlaCtrlInfo struct {
	field      CtrlFieldIR
	v          *tlaVar
	strictEnum bool
	enum       EnumIR
	seqBound   int
	setBound   int
}

type tlaLocalDecl struct {
	name string
	expr *ExprIR
}

type tlaActionMeta struct {
	act          *ActionIR
	reqByName    map[string]*tlaVar
	reqOrder     []*tlaVar
	reqBound     map[string]bool
	reqRefs      map[string]bool
	reqLater     map[string]bool
	collectLater bool
	localByName  map[string]*tlaVar
	localOrder   []*tlaVar
	localDecls   []tlaLocalDecl
	pcVar        *tlaVar
	wakeVar      *tlaVar
}

const tlaUnusedInputValue = "__unused__"

type tlaBinder struct {
	name   string
	domain string
}

type tlaSymPath struct {
	guards     []string
	env        map[string]string
	binders    []tlaBinder
	terminated bool
	emitCount  int
	zeroReq    bool
	skipBounds bool
}

func (p *tlaSymPath) clone() *tlaSymPath {
	out := &tlaSymPath{
		guards:     append([]string(nil), p.guards...),
		binders:    append([]tlaBinder(nil), p.binders...),
		terminated: p.terminated,
		emitCount:  p.emitCount,
		zeroReq:    p.zeroReq,
		skipBounds: p.skipBounds,
	}
	if p.env != nil {
		out.env = make(map[string]string, len(p.env))
		for k, v := range p.env {
			out.env[k] = v
		}
	}
	return out
}

func (p *tlaSymPath) setEnv(name, expr string) {
	if p.env == nil {
		p.env = map[string]string{}
	}
	p.env[name] = expr
}

type tlaEmitSite struct {
	boundary       string
	actor          string
	method         string
	idDomain       *tlaDomain
	payloadKeys    []string
	payloadDomains map[string]*tlaDomain
}

type tlaFireAction struct {
	reminder string
	owner    string
	opName   string
}

type tlaGen struct {
	ir                *ActorSpecIR
	module            string
	bounds            map[string]BoundIR
	enums             map[string]EnumIR
	allStrings        map[string]bool
	ctrlByField       map[string]*tlaCtrlInfo
	ctrlOrder         []*tlaCtrlInfo
	metas             map[string]*tlaActionMeta
	metaOrder         []*tlaActionMeta
	wakeTargets       map[string]bool
	reminders         []string
	reminderOwners    map[string]string
	deadlineReminders []string
	deadlineVarByName map[string]string
	fireActions       []tlaFireAction
	emits             []*tlaEmitSite
	hasEmits          bool
	outboxMsg         string
	outboxVar         *tlaVar
	networkVar        *tlaVar
	remindersVar      *tlaVar
	vars              []*tlaVar
	varByName         map[string]*tlaVar
	actionOps         []string
	actionFairOps     []string
	strongFairOps     []string
	dropOpNames       []string
	envOpNames        []string
	fireOpNames       []string
	deadlineOpNames   []string
	fairOpNames       []string
	maxSpecInt        int
	err               error
}

// GenerateTLA renders <ModuleName>.tla and <ModuleName>.cfg from ir.
func GenerateTLA(ir *ActorSpecIR, opts TLAGenOptions) (tlaBytes []byte, cfgBytes []byte, err error) {
	if ir == nil {
		return nil, nil, fmt.Errorf("specgen: cannot generate TLA from nil ActorSpecIR")
	}
	module := strings.TrimSpace(opts.ModuleName)
	if module == "" {
		module = strings.TrimSpace(ir.SpecName)
	}
	if !regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`).MatchString(module) {
		return nil, nil, fmt.Errorf("specgen: invalid TLA+ module name %q", module)
	}
	g, err := newTLAGen(ir, module)
	if err != nil {
		return nil, nil, err
	}
	tla, err := g.renderTLA()
	if err != nil {
		return nil, nil, err
	}
	cfg := g.renderCFG()
	return []byte(tla), []byte(cfg), nil
}

func newTLAGen(ir *ActorSpecIR, module string) (*tlaGen, error) {
	g := &tlaGen{
		ir:                ir,
		module:            module,
		bounds:            map[string]BoundIR{},
		enums:             map[string]EnumIR{},
		allStrings:        map[string]bool{},
		ctrlByField:       map[string]*tlaCtrlInfo{},
		metas:             map[string]*tlaActionMeta{},
		wakeTargets:       map[string]bool{},
		reminderOwners:    map[string]string{},
		deadlineVarByName: map[string]string{},
		varByName:         map[string]*tlaVar{},
	}
	g.registerBaseStrings()
	if err := g.validateTLAIR(); err != nil {
		return nil, err
	}
	if err := g.buildCtrlVars(); err != nil {
		return nil, err
	}
	g.collectWakeTargets()
	if err := g.buildActionMetas(); err != nil {
		return nil, err
	}
	g.collectRequestRefs()
	g.runDomainFixpoint()
	g.fallbackDomains()
	g.buildEmitSites()
	g.collectReminders()
	if err := g.finishVars(); err != nil {
		return nil, err
	}
	return g, nil
}

func (g *tlaGen) registerBaseStrings() {
	for _, e := range g.ir.Enums {
		g.enums[e.Name] = e
		for _, v := range e.Values {
			g.allStrings[v.Literal] = true
		}
	}
	for _, b := range g.ir.Bounds {
		g.bounds[b.Name] = b
		if !b.IsIntRange {
			for _, v := range b.Values {
				g.allStrings[v] = true
			}
		} else if b.MaxInt > g.maxSpecInt {
			g.maxSpecInt = b.MaxInt
		}
	}
	for _, f := range g.ir.CtrlFields {
		if s, ok := parseStringDefault(f.DefaultExpr); ok {
			g.allStrings[s] = true
		}
	}
}

func tlaQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func parseStringDefault(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if unq, err := strconv.Unquote(s); err == nil {
		return unq, true
	}
	if s == "empty" || s == "nil" {
		return "", false
	}
	if _, err := strconv.ParseBool(s); err == nil {
		return "", false
	}
	if _, err := strconv.ParseInt(s, 10, 64); err == nil {
		return "", false
	}
	return s, true
}

func parseBoolDefault(raw string) (bool, bool) {
	v, err := strconv.ParseBool(strings.TrimSpace(raw))
	return v, err == nil
}

func parseIntDefault(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return v, true
}

func (g *tlaGen) boundDomain(b BoundIR) *tlaDomain {
	if b.IsIntRange {
		return newIntDomain(b.MaxInt)
	}
	vals := append([]string(nil), b.Values...)
	sort.Strings(vals)
	return newStringDomain(vals...)
}

func (g *tlaGen) domainFromGoType(goType string) *tlaDomain {
	if e, ok := g.enums[goType]; ok {
		vals := make([]string, 0, len(e.Values))
		for _, v := range e.Values {
			vals = append(vals, v.Literal)
		}
		sort.Strings(vals)
		return newStringDomain(vals...)
	}
	switch goType {
	case "bool":
		return newBoolDomain()
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64":
		return newIntDomain(0)
	default:
		return newStringDomain()
	}
}

func (g *tlaGen) validateTLAIR() error {
	nonQuery := map[string]bool{}
	for i := range g.ir.Actions {
		if !g.ir.Actions[i].Query {
			nonQuery[g.ir.Actions[i].Name] = true
		}
	}
	ctrlNames, err := g.validateCtrlBounds()
	if err != nil {
		return err
	}
	if err := g.validateStructBounds(); err != nil {
		return err
	}
	if err := g.validateActionStages(ctrlNames, nonQuery); err != nil {
		return err
	}
	for _, target := range slices.Sorted(maps.Keys(g.wakeTargets)) {
		if !nonQuery[target] {
			return fmt.Errorf("specgen: WakeSelf target %q is not a non-query action", target)
		}
	}
	return nil
}

func (g *tlaGen) validateCtrlBounds() (map[string]bool, error) {
	ctrlNames := map[string]bool{}
	for _, f := range g.ir.CtrlFields {
		ctrlNames[f.Name] = true
		if f.BoundName != "" {
			if _, ok := g.bounds[f.BoundName]; !ok {
				return nil, fmt.Errorf("specgen: ctrl field %s references unknown bound %q", f.Name, f.BoundName)
			}
		}
		if f.ValBoundName != "" {
			if _, ok := g.bounds[f.ValBoundName]; !ok {
				return nil, fmt.Errorf("specgen: ctrl field %s references unknown bound %q", f.Name, f.ValBoundName)
			}
		}
	}
	return ctrlNames, nil
}

func (g *tlaGen) validateStructBounds() error {
	for _, st := range g.ir.StructTypes {
		for _, f := range st.Fields {
			if f.Bound != "" {
				if _, ok := g.bounds[f.Bound]; !ok {
					return fmt.Errorf("specgen: request field %s.%s references unknown bound %q", st.Name, f.Name, f.Bound)
				}
			}
		}
	}
	return nil
}

func (g *tlaGen) validateActionStages(ctrlNames, nonQuery map[string]bool) error {
	for i := range g.ir.Actions {
		act := &g.ir.Actions[i]
		if act.Query {
			continue
		}
		if len(act.Stages) == 0 {
			return fmt.Errorf("specgen: non-query action %s has no stages", act.Name)
		}
		for si := range act.Stages {
			stage := &act.Stages[si]
			if err := g.validateStmtSet(act.Name, ctrlNames, nonQuery, stage.Stmts); err != nil {
				return err
			}
			if stage.CutStmt != nil {
				if err := g.validateStmtSet(act.Name, ctrlNames, nonQuery, []StmtIR{*stage.CutStmt}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (g *tlaGen) validateStmtSet(actName string, ctrlNames, nonQuery map[string]bool, stmts []StmtIR) error {
	var firstErr error
	_ = tlaWalkStmts(stmts, func(st *StmtIR) error {
		if firstErr != nil {
			return firstErr
		}
		switch st.Kind {
		case StmtAssignCtrl, StmtSetAdd, StmtSetDel, StmtMapSet:
			if !ctrlNames[st.TargetField] {
				firstErr = fmt.Errorf("specgen: action %s references unknown ctrl field %q", actName, st.TargetField)
			}
		case StmtEmit:
			if b, ok := g.bounds["MaxOutbox"]; !ok || !b.IsIntRange {
				firstErr = fmt.Errorf("specgen: action %s uses Emit without int bound MaxOutbox", actName)
			}
		case StmtWakeSelf:
			if st.TargetMethod == "" || !nonQuery[st.TargetMethod] {
				firstErr = fmt.Errorf("specgen: action %s WakeSelf target %q is not a non-query action", actName, st.TargetMethod)
			}
			g.wakeTargets[st.TargetMethod] = true
		}
		return firstErr
	})
	return firstErr
}

func (g *tlaGen) buildCtrlVars() error {
	for _, field := range g.ir.CtrlFields {
		info, err := g.buildCtrlInfo(field)
		if err != nil {
			return err
		}
		g.ctrlByField[field.Name] = info
		g.ctrlOrder = append(g.ctrlOrder, info)
	}
	return nil
}

func (g *tlaGen) buildCtrlInfo(field CtrlFieldIR) (*tlaCtrlInfo, error) {
	info := &tlaCtrlInfo{field: field}
	var dom *tlaDomain
	var err error
	switch field.Kind {
	case FieldScalar:
		dom, err = g.buildScalarCtrlDomain(field, info)
	case FieldSeq:
		dom, err = g.buildSeqCtrlDomain(field, info)
	case FieldSet:
		dom, err = g.buildSetCtrlDomain(field, info)
	case FieldMap:
		dom = g.buildMapCtrlDomain(field)
	default:
		return nil, fmt.Errorf("specgen: ctrl field %s has unsupported kind %q", field.Name, field.Kind)
	}
	if err != nil {
		return nil, err
	}
	info.v = &tlaVar{name: snakeCase(field.Name), domain: dom}
	return info, nil
}

func (g *tlaGen) buildScalarCtrlDomain(field CtrlFieldIR, info *tlaCtrlInfo) (*tlaDomain, error) {
	if e, ok := g.enums[field.GoType]; ok {
		vals := make([]string, 0, len(e.Values))
		for _, v := range e.Values {
			vals = append(vals, v.Literal)
		}
		info.strictEnum = true
		info.enum = e
		return newStringDomain(vals...), nil
	}
	switch {
	case field.GoType == "bool":
		return newBoolDomain(), nil
	case isTLAIntGoType(field.GoType):
		maxInt := 0
		if field.BoundName != "" {
			b := g.bounds[field.BoundName]
			if !b.IsIntRange {
				return nil, fmt.Errorf("specgen: int ctrl field %s bound %q must be int", field.Name, field.BoundName)
			}
			maxInt = b.MaxInt
		} else if v, ok := parseIntDefault(field.DefaultExpr); ok && v > maxInt {
			maxInt = v
		}
		return newIntDomain(maxInt), nil
	default:
		dom := newStringDomain()
		if s, ok := parseStringDefault(field.DefaultExpr); ok {
			dom.strings[s] = true
		}
		return dom, nil
	}
}

func (g *tlaGen) buildSeqCtrlDomain(field CtrlFieldIR, info *tlaCtrlInfo) (*tlaDomain, error) {
	dom := newSeqDomain(g.domainFromGoType(field.ElemGoType))
	if field.BoundName != "" {
		b := g.bounds[field.BoundName]
		if !b.IsIntRange {
			return nil, fmt.Errorf("specgen: seq ctrl field %s bound %q must be int", field.Name, field.BoundName)
		}
		info.seqBound = b.MaxInt
	}
	return dom, nil
}

func (g *tlaGen) buildSetCtrlDomain(field CtrlFieldIR, info *tlaCtrlInfo) (*tlaDomain, error) {
	dom := newSetDomain(g.domainFromGoType(field.ElemGoType))
	if field.BoundName != "" {
		b := g.bounds[field.BoundName]
		if !b.IsIntRange {
			return nil, fmt.Errorf("specgen: set ctrl field %s bound %q must be int", field.Name, field.BoundName)
		}
		info.setBound = b.MaxInt
	}
	return dom, nil
}

func (g *tlaGen) buildMapCtrlDomain(field CtrlFieldIR) *tlaDomain {
	key := g.domainFromGoType(field.KeyGoType)
	if field.BoundName != "" {
		key = g.boundDomain(g.bounds[field.BoundName])
	}
	val := g.domainFromGoType(field.ElemGoType)
	if field.ValBoundName != "" {
		val = g.boundDomain(g.bounds[field.ValBoundName])
	}
	return newMapDomain(key, val)
}

func isTLAIntGoType(goType string) bool {
	switch goType {
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64":
		return true
	}
	return false
}

func (g *tlaGen) collectWakeTargets() {
	for i := range g.ir.Actions {
		act := &g.ir.Actions[i]
		if act.Query {
			continue
		}
		for si := range act.Stages {
			g.walkWakeInStmts(act.Stages[si].Stmts)
			if act.Stages[si].CutStmt != nil {
				g.walkWakeInStmts([]StmtIR{*act.Stages[si].CutStmt})
			}
		}
	}
}

func (g *tlaGen) walkWakeInStmts(stmts []StmtIR) {
	_ = tlaWalkStmts(stmts, func(st *StmtIR) error {
		if st.Kind == StmtWakeSelf && st.TargetMethod != "" {
			g.wakeTargets[st.TargetMethod] = true
		}
		return nil
	})
}

func (g *tlaGen) buildActionMetas() error {
	for i := range g.ir.Actions {
		act := &g.ir.Actions[i]
		if act.Query {
			continue
		}
		meta, err := g.buildActionMeta(act)
		if err != nil {
			return err
		}
		g.metas[act.Name] = meta
		g.metaOrder = append(g.metaOrder, meta)
	}
	return nil
}

func (g *tlaGen) buildActionMeta(act *ActionIR) (*tlaActionMeta, error) {
	meta := &tlaActionMeta{
		act:         act,
		reqByName:   map[string]*tlaVar{},
		reqBound:    map[string]bool{},
		reqRefs:     map[string]bool{},
		reqLater:    map[string]bool{},
		localByName: map[string]*tlaVar{},
	}
	if len(act.Stages) > 1 {
		pcVals := []string{"IDLE"}
		for k := 1; k < len(act.Stages); k++ {
			pcVals = append(pcVals, fmt.Sprintf("STAGE_%d", k))
		}
		meta.pcVar = &tlaVar{
			name:   "sf_" + act.Name + "_pc",
			domain: newStringDomain(pcVals...),
			init:   tlaQuote("IDLE"),
		}
	}
	if err := g.buildRequestVars(meta); err != nil {
		return nil, err
	}
	if err := g.collectLocals(meta); err != nil {
		return nil, err
	}
	if act.SingleFlight || act.Trigger == TriggerWake || g.wakeTargets[act.Name] || act.ReminderName != "" {
		meta.wakeVar = &tlaVar{
			name:   "sf_wake_" + act.Name,
			domain: newBoolDomain(),
			init:   "FALSE",
		}
	}
	return meta, nil
}

func (g *tlaGen) buildRequestVars(meta *tlaActionMeta) error {
	var st *StructTypeIR
	for i := range g.ir.StructTypes {
		if g.ir.StructTypes[i].Name == meta.act.ReqType {
			st = &g.ir.StructTypes[i]
			break
		}
	}
	if st == nil {
		return nil
	}
	for _, f := range st.Fields {
		var dom *tlaDomain
		if f.Bound != "" {
			dom = g.boundDomain(g.bounds[f.Bound])
			meta.reqBound[f.Name] = true
		} else {
			dom = g.domainFromGoType(f.GoType)
		}
		v := &tlaVar{
			name:    "sf_" + meta.act.Name + "_" + snakeCase(f.Name),
			domain:  dom,
			reqName: f.Name,
		}
		meta.reqByName[f.Name] = v
		meta.reqOrder = append(meta.reqOrder, v)
	}
	return nil
}

// collectRequestRefs marks request fields that TLA-translated expressions
// actually read. Unreferenced rich Go business fields (Principals, mutations,
// events) must stay opaque singletons instead of expanding to all string
// literals, which would otherwise multiply TLC's state space combinatorially.
func (g *tlaGen) collectRequestRefs() {
	for _, meta := range g.metaOrder {
		for si := range meta.act.Stages {
			meta.collectLater = si > 0
			stage := &meta.act.Stages[si]
			collectStmtRequestRefs(meta, stage.Stmts)
			if stage.CutGuard != nil {
				collectExprRequestRefs(meta, *stage.CutGuard)
			}
			if stage.CutStmt != nil {
				collectStmtRequestRefs(meta, []StmtIR{*stage.CutStmt})
			}
		}
		meta.collectLater = false
	}
}

func collectStmtRequestRefs(meta *tlaActionMeta, stmts []StmtIR) {
	for i := range stmts {
		st := &stmts[i]
		switch st.Kind {
		case StmtRequire, StmtAssignCtrl, StmtSetAdd, StmtSetDel, StmtLocalVar:
			if st.Expr != nil {
				collectExprRequestRefs(meta, *st.Expr)
			}
		case StmtMapSet:
			if st.KeyExpr != nil {
				collectExprRequestRefs(meta, *st.KeyExpr)
			}
			if st.Expr != nil {
				collectExprRequestRefs(meta, *st.Expr)
			}
		case StmtEmit:
			if st.EmitIDExpr != nil {
				collectExprRequestRefs(meta, *st.EmitIDExpr)
			}
			for _, kv := range st.EmitPayload {
				collectExprRequestRefs(meta, kv.Val)
			}
		case StmtIf:
			if st.Expr != nil {
				collectExprRequestRefs(meta, *st.Expr)
			}
			collectStmtRequestRefs(meta, st.ThenStmts)
			collectStmtRequestRefs(meta, st.ElseStmts)
		case StmtDomainEvalSwitch:
			for j := range st.Cases {
				for _, req := range st.Cases[j].BranchRequires {
					collectExprRequestRefs(meta, req)
				}
				collectStmtRequestRefs(meta, st.Cases[j].Stmts)
			}
		}
	}
}

func collectExprRequestRefs(meta *tlaActionMeta, e ExprIR) {
	if e.Kind == ExprReqField && e.Ident != "" {
		if _, ok := meta.reqByName[e.Ident]; ok {
			meta.reqRefs[e.Ident] = true
			if meta.collectLater {
				meta.reqLater[e.Ident] = true
			}
		}
	}
	for _, a := range e.Args {
		collectExprRequestRefs(meta, a)
	}
	keys := make([]string, 0, len(e.Fields))
	for k := range e.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		collectExprRequestRefs(meta, e.Fields[k])
	}
}

func (g *tlaGen) collectLocals(meta *tlaActionMeta) error {
	for si := range meta.act.Stages {
		stage := &meta.act.Stages[si]
		if err := g.collectLocalsInStmts(meta, stage.Stmts); err != nil {
			return err
		}
		if stage.CutStmt != nil {
			if err := g.collectLocalsInStmts(meta, []StmtIR{*stage.CutStmt}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *tlaGen) collectLocalsInStmts(meta *tlaActionMeta, stmts []StmtIR) error {
	var firstErr error
	_ = tlaWalkStmts(stmts, func(st *StmtIR) error {
		if firstErr != nil {
			return firstErr
		}
		switch st.Kind {
		case StmtLocalVar:
			dom := g.exprDomain(meta, *st.Expr)
			return g.addLocalVar(meta, st.LocalName, dom, st.Expr)
		case StmtEffectsCall:
			return g.addEffectsLocals(meta, st)
		}
		return nil
	})
	return firstErr
}

func (g *tlaGen) addLocalVar(meta *tlaActionMeta, localName string, dom *tlaDomain, decl *ExprIR) error {
	if localName == "" || localName == "_" {
		return nil
	}
	if _, exists := meta.localByName[localName]; exists {
		return fmt.Errorf("specgen: duplicate local %q in action %s", localName, meta.act.Name)
	}
	v := &tlaVar{name: "sf_" + meta.act.Name + "_" + snakeCase(localName), domain: dom}
	meta.localByName[localName] = v
	meta.localOrder = append(meta.localOrder, v)
	var copyExpr *ExprIR
	if decl != nil {
		c := *decl
		copyExpr = &c
	}
	meta.localDecls = append(meta.localDecls, tlaLocalDecl{name: localName, expr: copyExpr})
	return nil
}

func (g *tlaGen) addEffectsLocals(meta *tlaActionMeta, st *StmtIR) error {
	if st.LocalName != "" && st.LocalName != "_" {
		dom := g.effectsResultDomain(st.EffectsMethod)
		if err := g.addLocalVar(meta, st.LocalName, dom, nil); err != nil {
			return err
		}
	}
	if st.ErrLocalName != "" && st.ErrLocalName != "_" {
		if err := g.addLocalVar(meta, st.ErrLocalName, newBoolDomain(), nil); err != nil {
			return err
		}
	}
	return nil
}

func (g *tlaGen) effectsResultDomain(method string) *tlaDomain {
	for _, m := range g.ir.EffectsMethods {
		if m.Name == method && len(m.Results) > 0 {
			return g.domainFromGoType(m.Results[0])
		}
	}
	return newStringDomain()
}

func tlaWalkStmts(stmts []StmtIR, fn func(*StmtIR) error) error {
	for i := range stmts {
		st := &stmts[i]
		if err := fn(st); err != nil {
			return err
		}
		switch st.Kind {
		case StmtIf:
			if err := tlaWalkStmts(st.ThenStmts, fn); err != nil {
				return err
			}
			if err := tlaWalkStmts(st.ElseStmts, fn); err != nil {
				return err
			}
		case StmtDomainEvalSwitch:
			for j := range st.Cases {
				if err := tlaWalkStmts(st.Cases[j].Stmts, fn); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (g *tlaGen) registerLiteral(e ExprIR) {
	if e.Kind == ExprLitString || e.Kind == ExprEnumConst {
		if e.StrVal != "" {
			g.allStrings[e.StrVal] = true
		}
	}
}

func (g *tlaGen) exprDomain(meta *tlaActionMeta, e ExprIR) *tlaDomain {
	g.registerLiteral(e)
	switch e.Kind {
	case ExprLitString, ExprEnumConst:
		return newStringDomain(e.StrVal)
	case ExprLitBool, ExprLitNil:
		return newBoolDomain()
	case ExprLitInt:
		v := int(e.IntVal)
		if v < 0 {
			v = 0
		}
		return newIntDomain(v)
	case ExprCtrlField:
		if info, ok := g.ctrlByField[e.Ident]; ok {
			return info.v.domain.clone()
		}
		return newStringDomain()
	case ExprReqField:
		if meta != nil && e.Ident != "" {
			if v, ok := meta.reqByName[e.Ident]; ok {
				return v.domain.clone()
			}
		}
		return newStringDomain()
	case ExprLocalVar:
		if meta != nil {
			if v, ok := meta.localByName[e.Ident]; ok {
				return v.domain.clone()
			}
		}
		return newStringDomain()
	case ExprUnary:
		return g.unaryDomain(meta, e)
	case ExprBinary:
		return g.binaryDomain(meta, e)
	case ExprCallBuiltin:
		return g.builtinDomain(meta, e)
	default:
		return newStringDomain()
	}
}

func (g *tlaGen) unaryDomain(meta *tlaActionMeta, e ExprIR) *tlaDomain {
	if e.Op == "!" {
		return newBoolDomain()
	}
	if len(e.Args) > 0 {
		return g.exprDomain(meta, e.Args[0])
	}
	return newIntDomain(0)
}

func (g *tlaGen) binaryDomain(meta *tlaActionMeta, e ExprIR) *tlaDomain {
	switch e.Op {
	case "&&", "||", "==", "!=", "<", "<=", ">", ">=":
		return newBoolDomain()
	case "+", "-":
		maxInt := 0
		for _, a := range e.Args {
			d := g.exprDomain(meta, a)
			if d.kind == domInt && d.maxInt > maxInt {
				maxInt = d.maxInt
			}
		}
		return newIntDomain(maxInt)
	default:
		return newIntDomain(0)
	}
}

func (g *tlaGen) argDomain(meta *tlaActionMeta, e ExprIR, idx int) *tlaDomain {
	if idx < 0 || idx >= len(e.Args) {
		return newStringDomain()
	}
	return g.exprDomain(meta, e.Args[idx])
}

func (g *tlaGen) builtinDomain(meta *tlaActionMeta, e ExprIR) *tlaDomain {
	switch e.Builtin {
	case "SeqLen", "SetLen":
		return newIntDomain(g.maxSpecInt)
	case "SeqHead", "SetPeek", "MapGet":
		d := g.argDomain(meta, e, 0)
		switch d.kind {
		case domSeq, domSet, domMap:
			if d.elem != nil {
				return d.elem.clone()
			}
		}
		return newStringDomain()
	case "SeqTail", "SeqRemove":
		return g.argDomain(meta, e, 0)
	case "SeqAppend":
		seq := g.argDomain(meta, e, 0)
		if seq.kind != domSeq {
			seq = newSeqDomain(newStringDomain())
		}
		mergeDomainInto(seq.elem, g.argDomain(meta, e, 1))
		return seq
	case "SeqPrepend":
		seq := g.argDomain(meta, e, 1)
		if seq.kind != domSeq {
			seq = newSeqDomain(newStringDomain())
		}
		mergeDomainInto(seq.elem, g.argDomain(meta, e, 0))
		return seq
	case "PinID":
		return g.argDomain(meta, e, 0)
	case "Implies", "OutboxEmpty", "SetHas", "DomainResp":
		return newBoolDomain()
	default:
		return newStringDomain()
	}
}

func (g *tlaGen) runDomainFixpoint() {
	for iter := 0; iter < 32; iter++ {
		changed := false
		for _, meta := range g.metaOrder {
			if g.applyActionDomains(meta) {
				changed = true
			}
		}
		for i := range g.ir.Invariants {
			if g.propagateExpr(nil, g.ir.Invariants[i].Body) {
				changed = true
			}
		}
		for i := range g.ir.Liveness {
			if g.propagateExpr(nil, g.ir.Liveness[i].Premise) {
				changed = true
			}
			if g.propagateExpr(nil, g.ir.Liveness[i].Target) {
				changed = true
			}
		}
		if !changed {
			break
		}
	}
}

func (g *tlaGen) applyActionDomains(meta *tlaActionMeta) bool {
	changed := false
	for si := range meta.act.Stages {
		stage := &meta.act.Stages[si]
		if g.applyStmtsDomains(meta, stage.Stmts) {
			changed = true
		}
		if stage.CutGuard != nil && g.propagateExpr(meta, *stage.CutGuard) {
			changed = true
		}
		if stage.CutStmt != nil {
			if g.applyStmtDomain(meta, stage.CutStmt) {
				changed = true
			}
		}
	}
	return changed
}

func (g *tlaGen) applyStmtsDomains(meta *tlaActionMeta, stmts []StmtIR) bool {
	changed := false
	for i := range stmts {
		st := &stmts[i]
		if g.applyStmtDomain(meta, st) {
			changed = true
		}
		switch st.Kind {
		case StmtIf:
			if g.applyStmtsDomains(meta, st.ThenStmts) {
				changed = true
			}
			if g.applyStmtsDomains(meta, st.ElseStmts) {
				changed = true
			}
		case StmtDomainEvalSwitch:
			for j := range st.Cases {
				for _, req := range st.Cases[j].BranchRequires {
					if g.propagateExpr(meta, req) {
						changed = true
					}
				}
				if g.applyStmtsDomains(meta, st.Cases[j].Stmts) {
					changed = true
				}
			}
		}
	}
	return changed
}

func (g *tlaGen) applyStmtDomain(meta *tlaActionMeta, st *StmtIR) bool {
	switch st.Kind {
	case StmtAssignCtrl:
		return g.applyAssignCtrlDomain(meta, st)
	case StmtSetAdd, StmtSetDel:
		return g.applySetStmtDomain(meta, st)
	case StmtMapSet:
		return g.applyMapStmtDomain(meta, st)
	case StmtLocalVar:
		return g.applyLocalStmtDomain(meta, st)
	case StmtRequire, StmtIf:
		return st.Expr != nil && g.propagateExpr(meta, *st.Expr)
	case StmtEmit:
		return g.applyEmitStmtDomain(meta, st)
	case StmtEffectsCall:
		return g.applyEffectsStmtDomain(meta, st)
	case StmtReturn:
		return st.Expr != nil && g.propagateExpr(meta, *st.Expr)
	}
	return false
}

func (g *tlaGen) applyAssignCtrlDomain(meta *tlaActionMeta, st *StmtIR) bool {
	if st.Expr == nil {
		return false
	}
	changed := g.propagateExpr(meta, *st.Expr)
	info := g.ctrlByField[st.TargetField]
	if info != nil && !info.strictEnum {
		dst := g.mergeTargetForCtrl(info)
		if dst != nil && mergeDomainInto(dst, g.exprDomain(meta, *st.Expr)) {
			changed = true
		}
	}
	return changed
}

func (g *tlaGen) applySetStmtDomain(meta *tlaActionMeta, st *StmtIR) bool {
	if st.Expr == nil {
		return false
	}
	changed := g.propagateExpr(meta, *st.Expr)
	info := g.ctrlByField[st.TargetField]
	if info != nil && info.v.domain.kind == domSet {
		if mergeDomainInto(info.v.domain.elem, g.exprDomain(meta, *st.Expr)) {
			changed = true
		}
	}
	return changed
}

func (g *tlaGen) applyMapStmtDomain(meta *tlaActionMeta, st *StmtIR) bool {
	changed := g.propagateExprPtr(meta, st.KeyExpr) || g.propagateExprPtr(meta, st.Expr)
	info := g.ctrlByField[st.TargetField]
	if info == nil || info.v.domain.kind != domMap {
		return changed
	}
	if st.KeyExpr != nil && mergeDomainInto(info.v.domain.key, g.exprDomain(meta, *st.KeyExpr)) {
		changed = true
	}
	if st.Expr != nil && mergeDomainInto(info.v.domain.elem, g.exprDomain(meta, *st.Expr)) {
		changed = true
	}
	return changed
}

func (g *tlaGen) applyLocalStmtDomain(meta *tlaActionMeta, st *StmtIR) bool {
	if st.Expr == nil {
		return false
	}
	changed := g.propagateExpr(meta, *st.Expr)
	if v, ok := meta.localByName[st.LocalName]; ok {
		if mergeDomainInto(v.domain, g.exprDomain(meta, *st.Expr)) {
			changed = true
		}
	}
	return changed
}

func (g *tlaGen) applyEmitStmtDomain(meta *tlaActionMeta, st *StmtIR) bool {
	changed := g.propagateExprPtr(meta, st.EmitIDExpr)
	for _, kv := range st.EmitPayload {
		if g.propagateExpr(meta, kv.Val) {
			changed = true
		}
	}
	return changed
}

func (g *tlaGen) applyEffectsStmtDomain(meta *tlaActionMeta, st *StmtIR) bool {
	changed := false
	for _, a := range st.EffectsArgs {
		if g.propagateExpr(meta, a) {
			changed = true
		}
	}
	return changed
}

func (g *tlaGen) propagateExprPtr(meta *tlaActionMeta, e *ExprIR) bool {
	return e != nil && g.propagateExpr(meta, *e)
}

func (g *tlaGen) mergeTargetForCtrl(info *tlaCtrlInfo) *tlaDomain {
	switch info.v.domain.kind {
	case domStringSet, domSeq, domSet, domMap:
		return info.v.domain
	case domInt:
		if info.field.BoundName == "" {
			return info.v.domain
		}
	}
	return nil
}

func (g *tlaGen) propagateExpr(meta *tlaActionMeta, e ExprIR) bool {
	g.registerLiteral(e)
	changed := false
	switch e.Kind {
	case ExprUnary, ExprBinary:
		for _, a := range e.Args {
			if g.propagateExpr(meta, a) {
				changed = true
			}
		}
		if e.Kind == ExprBinary && len(e.Args) == 2 && isCompareOp(e.Op) {
			if g.propagateComparison(meta, e.Args[0], e.Args[1]) {
				changed = true
			}
			if g.propagateComparison(meta, e.Args[1], e.Args[0]) {
				changed = true
			}
		}
	case ExprCallBuiltin:
		for _, a := range e.Args {
			if g.propagateExpr(meta, a) {
				changed = true
			}
		}
		if g.propagateBuiltin(meta, e) {
			changed = true
		}
	case ExprComposite:
		keys := make([]string, 0, len(e.Fields))
		for k := range e.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if g.propagateExpr(meta, e.Fields[k]) {
				changed = true
			}
		}
	}
	return changed
}

func isCompareOp(op string) bool {
	switch op {
	case "==", "!=", "<", "<=", ">", ">=":
		return true
	}
	return false
}

func (g *tlaGen) propagateComparison(meta *tlaActionMeta, left, right ExprIR) bool {
	if left.Kind != ExprCtrlField {
		return false
	}
	info := g.ctrlByField[left.Ident]
	if info == nil || info.strictEnum || info.v.domain.kind != domStringSet {
		return false
	}
	return mergeDomainInto(info.v.domain, g.exprDomain(meta, right))
}

func (g *tlaGen) propagateBuiltin(meta *tlaActionMeta, e ExprIR) bool {
	switch e.Builtin {
	case "SeqHas":
		return g.propagateSeqElem(meta, e, 0, 1)
	case "SeqAppend":
		return g.propagateSeqElem(meta, e, 0, 1)
	case "SeqPrepend":
		return g.propagateSeqElem(meta, e, 1, 0)
	case "SetHas":
		return g.propagateSetElem(meta, e, 0, 1)
	case "MapGet":
		return g.propagateMapKey(meta, e)
	}
	return false
}

func (g *tlaGen) propagateSeqElem(meta *tlaActionMeta, e ExprIR, seqIdx, valIdx int) bool {
	if len(e.Args) <= seqIdx || len(e.Args) <= valIdx || e.Args[seqIdx].Kind != ExprCtrlField {
		return false
	}
	info := g.ctrlByField[e.Args[seqIdx].Ident]
	if info == nil || info.v.domain.kind != domSeq {
		return false
	}
	return mergeDomainInto(info.v.domain.elem, g.exprDomain(meta, e.Args[valIdx]))
}

func (g *tlaGen) propagateSetElem(meta *tlaActionMeta, e ExprIR, setIdx, valIdx int) bool {
	if len(e.Args) <= setIdx || len(e.Args) <= valIdx || e.Args[setIdx].Kind != ExprCtrlField {
		return false
	}
	info := g.ctrlByField[e.Args[setIdx].Ident]
	if info == nil || info.v.domain.kind != domSet {
		return false
	}
	return mergeDomainInto(info.v.domain.elem, g.exprDomain(meta, e.Args[valIdx]))
}

func (g *tlaGen) propagateMapKey(meta *tlaActionMeta, e ExprIR) bool {
	if len(e.Args) < 2 || e.Args[0].Kind != ExprCtrlField {
		return false
	}
	info := g.ctrlByField[e.Args[0].Ident]
	if info == nil || info.v.domain.kind != domMap {
		return false
	}
	return mergeDomainInto(info.v.domain.key, g.exprDomain(meta, e.Args[1]))
}

func (g *tlaGen) fallbackDomains() {
	for _, info := range g.ctrlOrder {
		g.fillEmptyStrings(info.v.domain)
	}
	for _, meta := range g.metaOrder {
		for name, v := range meta.reqByName {
			if meta.reqBound[name] {
				continue
			}
			if !meta.reqRefs[name] {
				v.domain = newStringDomain(tlaUnusedInputValue)
				continue
			}
			g.fillEmptyStrings(v.domain)
		}
		for _, v := range meta.localOrder {
			g.fillEmptyStrings(v.domain)
		}
	}
}

func (g *tlaGen) fillEmptyStrings(d *tlaDomain) {
	if d == nil {
		return
	}
	switch d.kind {
	case domStringSet:
		if len(d.strings) == 0 {
			if len(g.allStrings) == 0 {
				d.strings[""] = true
			}
			for s := range g.allStrings {
				d.strings[s] = true
			}
		}
	case domSeq, domSet:
		g.fillEmptyStrings(d.elem)
	case domMap:
		g.fillEmptyStrings(d.key)
		g.fillEmptyStrings(d.elem)
	}
}

func (g *tlaGen) buildEmitSites() {
	for _, meta := range g.metaOrder {
		for si := range meta.act.Stages {
			_ = tlaWalkStmts(meta.act.Stages[si].Stmts, func(st *StmtIR) error {
				if st.Kind == StmtEmit {
					g.addEmitSite(meta, st)
				}
				return nil
			})
		}
	}
	if len(g.emits) == 0 {
		return
	}
	g.hasEmits = true
	recs := make([]string, 0, len(g.emits))
	for _, site := range g.emits {
		recs = append(recs, emitRecordSetExpr(site))
	}
	if len(recs) == 1 {
		g.outboxMsg = recs[0]
		return
	}
	parts := make([]string, 0, len(recs))
	for _, r := range recs {
		parts = append(parts, "("+r+")")
	}
	g.outboxMsg = strings.Join(parts, " \\cup ")
}

func (g *tlaGen) addEmitSite(meta *tlaActionMeta, st *StmtIR) {
	site := &tlaEmitSite{
		boundary:       st.EmitBoundary,
		actor:          st.EmitActor,
		method:         st.EmitMethod,
		payloadDomains: map[string]*tlaDomain{},
	}
	if st.EmitIDExpr != nil {
		site.idDomain = g.exprDomain(meta, *st.EmitIDExpr)
	} else {
		site.idDomain = newStringDomain()
	}
	g.fillEmptyStrings(site.idDomain)
	for _, kv := range st.EmitPayload {
		dom := g.exprDomain(meta, kv.Val)
		g.fillEmptyStrings(dom)
		if existing, ok := site.payloadDomains[kv.Key]; ok {
			mergeDomainInto(existing, dom)
		} else {
			site.payloadDomains[kv.Key] = dom
		}
	}
	for k := range site.payloadDomains {
		site.payloadKeys = append(site.payloadKeys, k)
	}
	sort.Strings(site.payloadKeys)
	if len(site.payloadKeys) == 0 {
		site.payloadDomains["payload"] = newBoolDomain()
		site.payloadKeys = []string{"payload"}
	}
	g.emits = append(g.emits, site)
}

func emitRecordSetExpr(site *tlaEmitSite) string {
	payloadParts := make([]string, 0, len(site.payloadKeys))
	for _, k := range site.payloadKeys {
		payloadParts = append(payloadParts, fmt.Sprintf("%s : %s", k, site.payloadDomains[k].expr()))
	}
	return fmt.Sprintf("[boundary : {%s}, target_actor : {%s}, target_id : %s, target_method : {%s}, payload : [%s]]",
		tlaQuote(site.boundary), tlaQuote(site.actor), site.idDomain.expr(), tlaQuote(site.method), strings.Join(payloadParts, ", "))
}

func (g *tlaGen) finishVars() error {
	g.outboxVar = &tlaVar{name: "outbox", init: "<<>>"}
	g.networkVar = &tlaVar{name: "network", init: "{}"}
	g.remindersVar = &tlaVar{name: "reminders", init: "{}"}
	for _, info := range g.ctrlOrder {
		if err := g.initCtrlVar(info); err != nil {
			return err
		}
		if err := g.addVar(info.v); err != nil {
			return err
		}
	}
	for _, v := range []*tlaVar{g.outboxVar, g.networkVar, g.remindersVar} {
		if err := g.addVar(v); err != nil {
			return err
		}
	}
	if err := g.addDeadlineVars(); err != nil {
		return err
	}
	for _, meta := range g.metaOrder {
		if err := g.addMetaVars(meta); err != nil {
			return err
		}
	}
	return nil
}

func (g *tlaGen) addVar(v *tlaVar) error {
	if v == nil {
		return nil
	}
	if _, exists := g.varByName[v.name]; exists {
		return fmt.Errorf("specgen: duplicate TLA state variable %q", v.name)
	}
	g.varByName[v.name] = v
	g.vars = append(g.vars, v)
	return nil
}

func (g *tlaGen) addDeadlineVars() error {
	for _, r := range g.deadlineReminders {
		v := &tlaVar{
			name:   g.deadlineVarByName[r],
			domain: newStringDomain("none", "armed", "expired"),
			init:   tlaQuote("none"),
		}
		if err := g.addVar(v); err != nil {
			return err
		}
	}
	return nil
}

func (g *tlaGen) addMetaVars(meta *tlaActionMeta) error {
	if err := g.addVar(meta.pcVar); err != nil {
		return err
	}
	for _, v := range meta.reqOrder {
		if !meta.reqLater[v.reqName] {
			continue
		}
		v.init = v.domain.defaultValue()
		if err := g.addVar(v); err != nil {
			return err
		}
	}
	for _, v := range meta.localOrder {
		v.init = v.domain.defaultValue()
		if err := g.addVar(v); err != nil {
			return err
		}
	}
	return g.addVar(meta.wakeVar)
}

func (g *tlaGen) initCtrlVar(info *tlaCtrlInfo) error {
	f := info.field
	switch f.Kind {
	case FieldSeq:
		info.v.init = "<<>>"
	case FieldSet:
		info.v.init = "{}"
	case FieldMap:
		info.v.init = fmt.Sprintf("[k \\in %s |-> %s]", info.v.domain.key.expr(), info.v.domain.elem.defaultValue())
	case FieldScalar:
		init, err := scalarCtrlInit(f, info)
		if err != nil {
			return err
		}
		info.v.init = init
	}
	return nil
}

func scalarCtrlInit(f CtrlFieldIR, info *tlaCtrlInfo) (string, error) {
	if info.strictEnum {
		e := info.enum
		if s, ok := parseStringDefault(f.DefaultExpr); ok {
			for _, v := range e.Values {
				if v.Literal == s {
					return tlaQuote(s), nil
				}
			}
		}
		if len(e.Values) == 0 {
			return "", fmt.Errorf("specgen: enum %s has no values", f.GoType)
		}
		return tlaQuote(e.Values[0].Literal), nil
	}
	if info.v.domain.kind == domBool {
		if v, ok := parseBoolDefault(f.DefaultExpr); ok {
			if v {
				return "TRUE", nil
			}
			return "FALSE", nil
		}
		return "FALSE", nil
	}
	if info.v.domain.kind == domInt {
		if v, ok := parseIntDefault(f.DefaultExpr); ok && v >= 0 && v <= info.v.domain.maxInt {
			return strconv.Itoa(v), nil
		}
		return "0", nil
	}
	if s, ok := parseStringDefault(f.DefaultExpr); ok && info.v.domain.strings[s] {
		return tlaQuote(s), nil
	}
	return info.v.domain.defaultValue(), nil
}

func (g *tlaGen) collectReminders() {
	reminderSet, scheduledSet := g.scanReminderMentions()
	if g.ir.AckReminderName != "" {
		reminderSet[g.ir.AckReminderName] = true
	}
	g.reminders = sortedStringSet(reminderSet)
	g.deadlineReminders = sortedStringSet(scheduledSet)
	g.assignDeadlineVarNames()
	g.buildFireActions()
}

func (g *tlaGen) scanReminderMentions() (map[string]bool, map[string]bool) {
	reminderSet := map[string]bool{}
	scheduledSet := map[string]bool{}
	for _, meta := range g.metaOrder {
		g.recordActionReminder(meta, reminderSet)
		for si := range meta.act.Stages {
			stage := meta.act.Stages[si]
			_ = tlaWalkStmts(stage.Stmts, func(st *StmtIR) error {
				g.noteReminderMention(st.Kind, st.ReminderName, reminderSet, scheduledSet)
				return nil
			})
			if stage.CutStmt != nil {
				g.noteReminderMention(stage.CutStmt.Kind, stage.CutStmt.ReminderName, reminderSet, scheduledSet)
			}
		}
	}
	return reminderSet, scheduledSet
}

func (g *tlaGen) recordActionReminder(meta *tlaActionMeta, reminderSet map[string]bool) {
	name := meta.act.ReminderName
	if name == "" {
		return
	}
	reminderSet[name] = true
	if _, exists := g.reminderOwners[name]; !exists {
		g.reminderOwners[name] = meta.act.Name
	}
}

func (g *tlaGen) noteReminderMention(kind StmtKind, name string, reminderSet, scheduledSet map[string]bool) {
	if name == "" || (kind != StmtScheduleReminder && kind != StmtCancelReminder) {
		return
	}
	reminderSet[name] = true
	if kind == StmtScheduleReminder {
		scheduledSet[name] = true
	}
}

func sortedStringSet(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func (g *tlaGen) assignDeadlineVarNames() {
	used := map[string]bool{}
	for _, r := range g.deadlineReminders {
		base := "deadline_" + tlaSanitizeIdent(r)
		name := base
		for i := 2; used[name]; i++ {
			name = fmt.Sprintf("%s_%d", base, i)
		}
		used[name] = true
		g.deadlineVarByName[r] = name
	}
}

func (g *tlaGen) buildFireActions() {
	used := map[string]bool{}
	for _, r := range g.reminders {
		owner, ok := g.reminderOwners[r]
		if !ok {
			continue
		}
		base := "FireReminder_" + tlaSanitizeIdent(r)
		name := base
		for i := 2; used[name]; i++ {
			name = fmt.Sprintf("%s_%d", base, i)
		}
		used[name] = true
		g.fireActions = append(g.fireActions, tlaFireAction{reminder: r, owner: owner, opName: name})
		g.fireOpNames = append(g.fireOpNames, name)
	}
}

func tlaSanitizeIdent(s string) string {
	var b strings.Builder
	for i, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9' && i > 0) || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" || ((out[0] < 'a' || out[0] > 'z') && (out[0] < 'A' || out[0] > 'Z')) {
		out = "R_" + out
	}
	return out
}

func (g *tlaGen) renderCFG() string {
	var b strings.Builder
	writeStr(&b, "SPECIFICATION Spec\n")
	writeStr(&b, "INVARIANT TypeOK\n")
	for _, inv := range g.ir.Invariants {
		writef(&b, "INVARIANT %s\n", inv.Name)
	}
	for _, live := range g.ir.Liveness {
		writef(&b, "PROPERTY %s\n", live.Name)
	}
	return b.String()
}

func (g *tlaGen) renderTLA() (string, error) {
	var b strings.Builder
	writef(&b, "---- MODULE %s ----\n", g.module)
	writeStr(&b, "EXTENDS Naturals, Sequences, FiniteSets, TLC\n\n")
	for _, bound := range g.ir.Bounds {
		if bound.IsIntRange {
			writef(&b, "%s == %d\n", bound.Name, bound.MaxInt)
			continue
		}
		vals := append([]string(nil), bound.Values...)
		sort.Strings(vals)
		quoted := make([]string, 0, len(vals))
		for _, v := range vals {
			quoted = append(quoted, tlaQuote(v))
		}
		writef(&b, "%s == {%s}\n", bound.Name, strings.Join(quoted, ", "))
	}
	remQuoted := make([]string, 0, len(g.reminders))
	for _, r := range g.reminders {
		remQuoted = append(remQuoted, tlaQuote(r))
	}
	writef(&b, "ReminderNames == {%s}\n", strings.Join(remQuoted, ", "))
	if g.hasEmits {
		writef(&b, "OutboxMsg == %s\n", g.outboxMsg)
	}
	writeStr(&b, "\n")

	varNames := make([]string, 0, len(g.vars))
	for _, v := range g.vars {
		varNames = append(varNames, v.name)
	}
	writef(&b, "VARIABLES %s\n", strings.Join(varNames, ", "))
	writef(&b, "vars == <<%s>>\n\n", strings.Join(varNames, ", "))

	writeStr(&b, "Init ==\n")
	for _, v := range g.vars {
		init := v.init
		if init == "" {
			init = v.domain.defaultValue()
		}
		writef(&b, "    /\\ %s = %s\n", v.name, init)
	}
	writeStr(&b, "\n")

	g.renderActions(&b)
	g.renderEnvActions(&b)
	g.renderIdlePredicates(&b)
	g.renderNext(&b)
	g.renderSpec(&b)
	g.renderTypeOK(&b)
	g.renderInvariants(&b)
	g.renderLiveness(&b)

	if g.err != nil {
		return "", g.err
	}
	writeStr(&b, "====\n")
	return b.String(), nil
}

func tlaWriteOp(b *strings.Builder, name string, items []string) {
	writef(b, "%s ==\n", name)
	for _, item := range items {
		writef(b, "    /\\ %s\n", item)
	}
	writeStr(b, "\n")
}

func (g *tlaGen) renderActions(b *strings.Builder) {
	for _, meta := range g.metaOrder {
		act := meta.act
		stage0 := &act.Stages[0]
		switch act.Trigger {
		case TriggerRPC:
			opName := act.Name + "_RPC"
			guards := g.externalRPCGuards()
			if deadlineVar, tracked := g.deadlineVarByName[act.ReminderName]; tracked && act.ReminderName != "" {
				guards = append(guards, fmt.Sprintf("(%s /= %s)", deadlineVar, tlaQuote("expired")))
			}
			formula := g.buildRPCFormula(meta, stage0, guards)
			writef(b, "%s ==\n    %s\n\n", opName, formula)
			g.actionOps = append(g.actionOps, opName)
			if meta.wakeVar != nil {
				drainName := act.Name + "_WakeDrain"
				guards := []string{fmt.Sprintf("(%s = TRUE)", meta.wakeVar.name)}
				if meta.pcVar != nil {
					guards = append(guards, fmt.Sprintf("(%s = %s)", meta.pcVar.name, tlaQuote("IDLE")))
				}
				drain := g.buildStageFormula(meta, 0, stage0, false, true, true)
				writef(b, "%s ==\n    %s\n\n", drainName, tlaCombineFormula(guards, drain))
				g.actionOps = append(g.actionOps, drainName)
				g.appendWakeDrainFairOp(drainName, meta)
			}
		case TriggerWake:
			opName := act.Name + "_Entry"
			guards := g.entryGuards(meta)
			formula := g.buildStageFormula(meta, 0, stage0, false, true, true)
			writef(b, "%s ==\n    %s\n\n", opName, tlaCombineFormula(guards, formula))
			g.actionOps = append(g.actionOps, opName)
			g.appendEntryFairOp(opName, meta)
			if meta.wakeVar != nil {
				drainName := act.Name + "_WakeDrain"
				drainGuards := []string{fmt.Sprintf("(%s = TRUE)", meta.wakeVar.name)}
				if meta.pcVar != nil {
					drainGuards = append(drainGuards, fmt.Sprintf("(%s = %s)", meta.pcVar.name, tlaQuote("IDLE")))
				}
				if pre := g.stagePrecondition(meta, stage0); pre != "" {
					drainGuards = append(drainGuards, fmt.Sprintf("(~(%s))", pre))
				}
				drainItems := append(append([]string(nil), drainGuards...), g.envAssignItems(map[string]string{meta.wakeVar.name: "FALSE"})...)
				tlaWriteOp(b, drainName, drainItems)
				g.actionOps = append(g.actionOps, drainName)
				g.appendWakeDrainFairOp(drainName, meta)
			}
		default:
			opName := act.Name + "_Entry"
			guards := g.entryGuards(meta)
			formula := g.buildStageFormula(meta, 0, stage0, false, true, true)
			writef(b, "%s ==\n    %s\n\n", opName, tlaCombineFormula(guards, formula))
			g.actionOps = append(g.actionOps, opName)
			g.appendEntryFairOp(opName, meta)
		}
		for k := 1; k < len(act.Stages); k++ {
			opName := fmt.Sprintf("%s_Stage%d", act.Name, k)
			var guards []string
			if meta.pcVar != nil {
				guards = append(guards, fmt.Sprintf("(%s = %s)", meta.pcVar.name, tlaQuote(fmt.Sprintf("STAGE_%d", k))))
			}
			formula := g.buildStageFormula(meta, k, &act.Stages[k], false, false, false)
			writef(b, "%s ==\n    %s\n\n", opName, tlaCombineFormula(guards, formula))
			g.actionOps = append(g.actionOps, opName)
			g.actionFairOps = append(g.actionFairOps, opName)
		}
	}
}

func (g *tlaGen) externalRPCGuards() []string {
	var guards []string
	for _, m := range g.metaOrder {
		if m.pcVar != nil {
			guards = append(guards, fmt.Sprintf("(%s = %s)", m.pcVar.name, tlaQuote("IDLE")))
		}
	}
	return guards
}

func (g *tlaGen) appendEntryFairOp(opName string, meta *tlaActionMeta) {
	if meta.wakeVar != nil {
		// A queued wake may be transiently dropped by the environment; strong
		// fairness is required so repeated wake losses cannot starve dispatch.
		g.strongFairOps = append(g.strongFairOps, opName)
		return
	}
	g.actionFairOps = append(g.actionFairOps, opName)
}

func (g *tlaGen) hasDroppableWake(meta *tlaActionMeta) bool {
	if meta.wakeVar == nil || meta.act.ReminderName == "" {
		return false
	}
	_, tracked := g.deadlineVarByName[meta.act.ReminderName]
	return tracked
}

func (g *tlaGen) appendWakeDrainFairOp(opName string, meta *tlaActionMeta) {
	if g.hasDroppableWake(meta) {
		g.strongFairOps = append(g.strongFairOps, opName)
		return
	}
	g.actionFairOps = append(g.actionFairOps, opName)
}

func (g *tlaGen) entryGuards(meta *tlaActionMeta) []string {
	var guards []string
	if meta.pcVar != nil {
		guards = append(guards, fmt.Sprintf("(%s = %s)", meta.pcVar.name, tlaQuote("IDLE")))
	}
	if meta.wakeVar != nil {
		// Reminder registration alone is insufficient: only a delivered wake or
		// FireReminder after deadline expiry may arm the entry action.
		guards = append(guards, fmt.Sprintf("(%s = TRUE)", meta.wakeVar.name))
	} else if meta.act.ReminderName != "" {
		guards = append(guards, fmt.Sprintf("(%s \\in reminders)", tlaQuote(meta.act.ReminderName)))
	}
	return guards
}

func tlaCombineFormula(guards []string, formula string) string {
	if formula == "" {
		formula = "FALSE"
	}
	parts := append([]string(nil), guards...)
	parts = append(parts, "("+formula+")")
	return strings.Join(parts, " /\\ ")
}

func (g *tlaGen) buildRPCFormula(meta *tlaActionMeta, stage *StageIR, guards []string) string {
	p := &tlaSymPath{env: map[string]string{}}
	for _, rv := range meta.reqOrder {
		bname := "v_" + rv.name
		p.binders = append(p.binders, tlaBinder{name: bname, domain: rv.domain.expr()})
		p.setEnv(rv.name, bname)
	}
	paths := g.execStage(meta, 0, stage, []*tlaSymPath{p})
	var wakeGuards []string
	for _, m := range g.metaOrder {
		if m.wakeVar != nil {
			wakeGuards = append(wakeGuards, fmt.Sprintf("(%s = FALSE)", m.wakeVar.name))
		}
	}
	for _, path := range paths {
		if !g.pathTriggersWake(meta, path) {
			path.guards = append(path.guards, wakeGuards...)
		}
	}
	formula := g.renderPaths(meta, paths)
	return tlaCombineFormula(guards, formula)
}

func (g *tlaGen) pathTriggersWake(meta *tlaActionMeta, p *tlaSymPath) bool {
	for _, m := range g.metaOrder {
		if m.wakeVar != nil && p.env[m.wakeVar.name] == "TRUE" {
			return true
		}
	}
	if meta.pcVar == nil {
		return false
	}
	pc := p.env[meta.pcVar.name]
	if pc == "" || pc == tlaQuote("IDLE") {
		return false
	}
	stageIdx := 1
	if _, err := fmt.Sscanf(pc, `"STAGE_%d"`, &stageIdx); err != nil {
		return true
	}
	for k := stageIdx; k < len(meta.act.Stages); k++ {
		stage := &meta.act.Stages[k]
		if stage.Cut == CutWakeSelf {
			return true
		}
		for _, st := range stage.Stmts {
			if st.Kind == StmtWakeSelf {
				return true
			}
		}
	}
	return false
}

func (g *tlaGen) stagePrecondition(meta *tlaActionMeta, stage *StageIR) string {
	p := &tlaSymPath{env: map[string]string{}, zeroReq: true, skipBounds: true}
	for _, rv := range meta.reqOrder {
		zero := tlaZeroLiteral(rv.domain)
		if meta.reqLater[rv.reqName] {
			p.guards = append(p.guards, fmt.Sprintf("(%s = %s)", rv.name, zero))
		} else {
			p.setEnv(rv.name, zero)
		}
	}
	paths := g.execStmts(meta, stage.Stmts, []*tlaSymPath{p})
	conds := make([]string, 0, len(paths))
	for _, path := range paths {
		guards := make([]string, 0, len(path.guards))
		for _, guard := range path.guards {
			guards = append(guards, "("+guard+")")
		}
		if len(guards) == 0 {
			return ""
		}
		conds = append(conds, "("+strings.Join(guards, " /\\ ")+")")
	}
	if len(conds) == 0 {
		return "FALSE"
	}
	return strings.Join(conds, " \\/ ")
}

func (g *tlaGen) buildStageFormula(meta *tlaActionMeta, stageIdx int, stage *StageIR, bindReq, clearWake, zeroReq bool) string {
	p := &tlaSymPath{env: map[string]string{}}
	if clearWake && meta.wakeVar != nil {
		p.setEnv(meta.wakeVar.name, "FALSE")
	}
	if bindReq {
		for _, rv := range meta.reqOrder {
			bname := "v_" + rv.name
			p.binders = append(p.binders, tlaBinder{name: bname, domain: rv.domain.expr()})
			p.setEnv(rv.name, bname)
		}
	} else if zeroReq {
		p.zeroReq = true
		for _, rv := range meta.reqOrder {
			zero := tlaZeroLiteral(rv.domain)
			if meta.reqLater[rv.reqName] {
				p.guards = append(p.guards, fmt.Sprintf("(%s = %s)", rv.name, zero))
			} else {
				p.setEnv(rv.name, zero)
			}
		}
	}
	paths := g.execStage(meta, stageIdx, stage, []*tlaSymPath{p})
	return g.renderPaths(meta, paths)
}

func tlaZeroLiteral(d *tlaDomain) string {
	if d == nil {
		return `""`
	}
	switch d.kind {
	case domBool:
		return "FALSE"
	case domInt:
		return "0"
	case domSeq:
		return "<<>>"
	case domSet:
		return "{}"
	case domMap:
		return d.defaultValue()
	default:
		return `""`
	}
}

func (g *tlaGen) execStage(meta *tlaActionMeta, stageIdx int, stage *StageIR, paths []*tlaSymPath) []*tlaSymPath {
	pre := g.stageGuards(meta, stage)
	for _, p := range paths {
		p.guards = append(p.guards, pre...)
	}
	paths = g.execStmts(meta, stage.Stmts, paths)
	var out []*tlaSymPath
	for _, p := range paths {
		if p.terminated {
			if meta.pcVar != nil {
				p.setEnv(meta.pcVar.name, tlaQuote("IDLE"))
				g.resetLiveRequestVars(meta, p)
			}
			out = append(out, p)
			continue
		}
		for _, cp := range g.applyCut(meta, stage, p) {
			if meta.pcVar != nil {
				next := "IDLE"
				if stageIdx+1 < len(meta.act.Stages) {
					next = fmt.Sprintf("STAGE_%d", stageIdx+1)
				}
				cp.setEnv(meta.pcVar.name, tlaQuote(next))
				if next == "IDLE" {
					g.resetLiveRequestVars(meta, cp)
				}
			}
			out = append(out, cp)
		}
	}
	return out
}

func (g *tlaGen) resetLiveRequestVars(meta *tlaActionMeta, p *tlaSymPath) {
	for _, v := range meta.reqOrder {
		if meta.reqLater[v.reqName] {
			p.setEnv(v.name, v.domain.defaultValue())
		}
	}
}

func (g *tlaGen) stageGuards(meta *tlaActionMeta, stage *StageIR) []string {
	var guards []string
	seenSeq := map[string]bool{}
	seenInt := map[string]bool{}
	addSeqGuard := func(field string) {
		info := g.ctrlByField[field]
		if info == nil || info.v.domain.kind != domSeq || info.field.BoundName == "" || seenSeq[field] {
			return
		}
		seenSeq[field] = true
		guards = append(guards, fmt.Sprintf("(Len(%s) < %s)", info.v.name, info.field.BoundName))
	}
	addIntGuard := func(field string) {
		info := g.ctrlByField[field]
		if info == nil || info.v.domain.kind != domInt || info.field.BoundName == "" || seenInt[field] {
			return
		}
		seenInt[field] = true
		guards = append(guards, fmt.Sprintf("(%s < %s)", info.v.name, info.field.BoundName))
	}
	_ = tlaWalkStmts(stage.Stmts, func(st *StmtIR) error {
		if st.Kind == StmtAssignCtrl && st.Expr != nil {
			if st.Expr.Kind == ExprBinary && st.Expr.Op == "+" {
				addIntGuard(st.TargetField)
			}
			if st.Expr.Kind == ExprCallBuiltin && st.Expr.Builtin == "SeqAppend" && len(st.Expr.Args) > 0 && st.Expr.Args[0].Kind == ExprCtrlField {
				addSeqGuard(st.Expr.Args[0].Ident)
			}
		}
		tlaWalkExprValue(*st, func(e ExprIR) {
			if e.Kind == ExprCallBuiltin && e.Builtin == "SeqAppend" && len(e.Args) > 0 && e.Args[0].Kind == ExprCtrlField {
				addSeqGuard(e.Args[0].Ident)
			}
		})
		return nil
	})
	return guards
}

func tlaWalkExprValue(st StmtIR, fn func(ExprIR)) {
	if st.Expr != nil {
		tlaWalkExpr(*st.Expr, fn)
	}
	if st.KeyExpr != nil {
		tlaWalkExpr(*st.KeyExpr, fn)
	}
	if st.EmitIDExpr != nil {
		tlaWalkExpr(*st.EmitIDExpr, fn)
	}
	for _, a := range st.EffectsArgs {
		tlaWalkExpr(a, fn)
	}
	for _, kv := range st.EmitPayload {
		tlaWalkExpr(kv.Val, fn)
	}
	for i := range st.Cases {
		for _, req := range st.Cases[i].BranchRequires {
			tlaWalkExpr(req, fn)
		}
	}
}

func tlaWalkExpr(e ExprIR, fn func(ExprIR)) {
	fn(e)
	for _, a := range e.Args {
		tlaWalkExpr(a, fn)
	}
	keys := make([]string, 0, len(e.Fields))
	for k := range e.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		tlaWalkExpr(e.Fields[k], fn)
	}
}

func (g *tlaGen) renderPaths(meta *tlaActionMeta, paths []*tlaSymPath) string {
	if len(paths) == 0 {
		return "FALSE"
	}
	parts := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == nil {
			continue
		}
		parts = append(parts, g.renderPath(meta, p))
	}
	if len(parts) == 0 {
		return "FALSE"
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return "(" + strings.Join(parts, " \\/ ") + ")"
}

func (g *tlaGen) renderPath(meta *tlaActionMeta, p *tlaSymPath) string {
	var items []string
	for _, guard := range p.guards {
		if strings.TrimSpace(guard) != "" {
			items = append(items, "("+guard+")")
		}
	}
	for _, v := range g.vars {
		if expr, ok := p.env[v.name]; ok {
			items = append(items, fmt.Sprintf("(%s' = %s)", v.name, expr))
		} else {
			items = append(items, fmt.Sprintf("(UNCHANGED %s)", v.name))
		}
	}
	formula := "(" + strings.Join(items, " /\\ ") + ")"
	for i := len(p.binders) - 1; i >= 0; i-- {
		b := p.binders[i]
		formula = fmt.Sprintf("(\\E %s \\in %s : %s)", b.name, b.domain, formula)
	}
	return formula
}

func (g *tlaGen) execStmts(meta *tlaActionMeta, stmts []StmtIR, paths []*tlaSymPath) []*tlaSymPath {
	cur := paths
	for i := range stmts {
		var next []*tlaSymPath
		for _, p := range cur {
			if p.terminated {
				next = append(next, p)
				continue
			}
			next = append(next, g.execStmt(meta, p, &stmts[i])...)
		}
		cur = next
	}
	return cur
}

func (g *tlaGen) execStmt(meta *tlaActionMeta, p *tlaSymPath, st *StmtIR) []*tlaSymPath {
	switch st.Kind {
	case StmtRequire:
		if st.Expr != nil {
			p.guards = append(p.guards, g.translateExpr(meta, p.env, *st.Expr))
		}
		return []*tlaSymPath{p}
	case StmtAssignCtrl:
		if st.Expr != nil {
			vname := snakeCase(st.TargetField)
			p.setEnv(vname, g.translateExpr(meta, p.env, *st.Expr))
		}
		return []*tlaSymPath{p}
	case StmtSetAdd:
		if st.Expr != nil {
			vname := snakeCase(st.TargetField)
			old := tlaCurrentVar(p.env, vname)
			p.setEnv(vname, fmt.Sprintf("((%s) \\cup {%s})", old, g.translateExpr(meta, p.env, *st.Expr)))
		}
		return []*tlaSymPath{p}
	case StmtSetDel:
		if st.Expr != nil {
			vname := snakeCase(st.TargetField)
			old := tlaCurrentVar(p.env, vname)
			p.setEnv(vname, fmt.Sprintf("((%s) \\ {%s})", old, g.translateExpr(meta, p.env, *st.Expr)))
		}
		return []*tlaSymPath{p}
	case StmtMapSet:
		if st.Expr != nil && st.KeyExpr != nil {
			vname := snakeCase(st.TargetField)
			old := tlaCurrentVar(p.env, vname)
			key := g.translateExpr(meta, p.env, *st.KeyExpr)
			val := g.translateExpr(meta, p.env, *st.Expr)
			p.setEnv(vname, fmt.Sprintf("([%s EXCEPT ![%s] = %s])", old, key, val))
		}
		return []*tlaSymPath{p}
	case StmtLocalVar:
		if st.Expr != nil {
			if v, ok := meta.localByName[st.LocalName]; ok {
				p.setEnv(v.name, g.translateExpr(meta, p.env, *st.Expr))
			}
		}
		return []*tlaSymPath{p}
	case StmtIf:
		return g.execStmtIf(meta, p, st)
	case StmtDomainEvalSwitch:
		return g.execStmtDomainEvalSwitch(meta, p, st)
	case StmtEmit:
		return g.execStmtEmit(meta, p, st)
	case StmtEffectsCall:
		g.bindEffects(meta, p, st)
		return []*tlaSymPath{p}
	case StmtWakeSelf:
		if target, ok := g.metas[st.TargetMethod]; ok && target.wakeVar != nil {
			p.setEnv(target.wakeVar.name, "TRUE")
		}
		return []*tlaSymPath{p}
	case StmtScheduleReminder:
		if st.ReminderName != "" {
			return g.scheduleReminderPaths(p, st.ReminderName)
		}
		return []*tlaSymPath{p}
	case StmtCancelReminder:
		if st.ReminderName != "" {
			return []*tlaSymPath{g.cancelReminderPath(p, st.ReminderName)}
		}
		return []*tlaSymPath{p}
	case StmtReturn:
		p.terminated = true
		return []*tlaSymPath{p}
	default:
		return []*tlaSymPath{p}
	}
}

func (g *tlaGen) execStmtIf(meta *tlaActionMeta, p *tlaSymPath, st *StmtIR) []*tlaSymPath {
	if st.Expr == nil {
		return []*tlaSymPath{p}
	}
	cond := g.translateExpr(meta, p.env, *st.Expr)
	tp := p.clone()
	tp.guards = append(tp.guards, "("+cond+")")
	thenPaths := g.execStmts(meta, st.ThenStmts, []*tlaSymPath{tp})
	ep := p.clone()
	ep.guards = append(ep.guards, "(~("+cond+"))")
	elsePaths := g.execStmts(meta, st.ElseStmts, []*tlaSymPath{ep})
	return append(thenPaths, elsePaths...)
}

func (g *tlaGen) execStmtDomainEvalSwitch(meta *tlaActionMeta, p *tlaSymPath, st *StmtIR) []*tlaSymPath {
	var out []*tlaSymPath
	for i := range st.Cases {
		c := &st.Cases[i]
		cp := p.clone()
		impossible := false
		for _, req := range c.BranchRequires {
			if cp.zeroReq {
				if val, ok := tlaEvalZeroExpr(meta, req); ok {
					if b, isBool := val.(bool); isBool {
						if !b {
							impossible = true
							break
						}
						continue
					}
				}
			}
			cp.guards = append(cp.guards, g.translateExpr(meta, cp.env, req))
		}
		if impossible {
			continue
		}
		out = append(out, g.execStmts(meta, c.Stmts, []*tlaSymPath{cp})...)
	}
	return out
}

func tlaZeroReqValue(v *tlaVar) any {
	if v == nil || v.domain == nil {
		return ""
	}
	switch v.domain.kind {
	case domBool:
		return false
	case domInt:
		return int64(0)
	default:
		return ""
	}
}

func tlaEvalZeroExpr(meta *tlaActionMeta, e ExprIR) (any, bool) {
	switch e.Kind {
	case ExprLitString:
		return e.StrVal, true
	case ExprLitBool:
		return e.BoolVal, true
	case ExprLitInt:
		return e.IntVal, true
	case ExprEnumConst:
		if e.StrVal != "" {
			return e.StrVal, true
		}
		return e.Ident, true
	case ExprReqField:
		if meta == nil || meta.reqLater[e.Ident] {
			return nil, false
		}
		v, ok := meta.reqByName[e.Ident]
		if !ok {
			return nil, false
		}
		return tlaZeroReqValue(v), true
	case ExprUnary:
		if e.Op != "!" || len(e.Args) != 1 {
			return nil, false
		}
		val, ok := tlaEvalZeroExpr(meta, e.Args[0])
		if !ok {
			return nil, false
		}
		b, ok := val.(bool)
		if !ok {
			return nil, false
		}
		return !b, true
	case ExprBinary:
		if len(e.Args) != 2 {
			return nil, false
		}
		left, ok := tlaEvalZeroExpr(meta, e.Args[0])
		if !ok {
			return nil, false
		}
		right, ok := tlaEvalZeroExpr(meta, e.Args[1])
		if !ok {
			return nil, false
		}
		return tlaEvalZeroBinary(e.Op, left, right)
	default:
		return nil, false
	}
}

func tlaEvalZeroBinary(op string, left, right any) (any, bool) {
	switch op {
	case "&&", "||":
		lb, lok := left.(bool)
		rb, rok := right.(bool)
		if !lok || !rok {
			return nil, false
		}
		if op == "&&" {
			return lb && rb, true
		}
		return lb || rb, true
	case "==", "!=":
		eq, ok := tlaConstEqual(left, right)
		if !ok {
			return nil, false
		}
		if op == "==" {
			return eq, true
		}
		return !eq, true
	default:
		return nil, false
	}
}

func tlaConstEqual(left, right any) (bool, bool) {
	switch lv := left.(type) {
	case string:
		rv, ok := right.(string)
		return lv == rv, ok
	case bool:
		rv, ok := right.(bool)
		return lv == rv, ok
	case int64:
		rv, ok := right.(int64)
		return lv == rv, ok
	default:
		return false, false
	}
}

func (g *tlaGen) execStmtEmit(meta *tlaActionMeta, p *tlaSymPath, st *StmtIR) []*tlaSymPath {
	if st.EmitIDExpr == nil {
		return []*tlaSymPath{p}
	}
	p.emitCount++
	if _, ok := g.bounds["MaxOutbox"]; ok && !p.skipBounds {
		p.guards = append(p.guards, fmt.Sprintf("(Len(outbox) + %d <= MaxOutbox)", p.emitCount))
	}
	old := tlaCurrentVar(p.env, "outbox")
	idExpr := g.translateExpr(meta, p.env, *st.EmitIDExpr)
	kvs := append([]EmitKV(nil), st.EmitPayload...)
	sort.SliceStable(kvs, func(i, j int) bool { return kvs[i].Key < kvs[j].Key })
	payload := make([]string, 0, len(kvs))
	for _, kv := range kvs {
		payload = append(payload, fmt.Sprintf("%s |-> %s", kv.Key, g.translateExpr(meta, p.env, kv.Val)))
	}
	record := fmt.Sprintf("[boundary |-> %s, target_actor |-> %s, target_id |-> %s, target_method |-> %s, payload |-> [%s]]",
		tlaQuote(st.EmitBoundary), tlaQuote(st.EmitActor), idExpr, tlaQuote(st.EmitMethod), strings.Join(payload, ", "))
	p.setEnv("outbox", fmt.Sprintf("Append(%s, %s)", old, record))
	return []*tlaSymPath{p}
}

func tlaCurrentVar(env map[string]string, name string) string {
	if v, ok := env[name]; ok {
		return v
	}
	return name
}

func (g *tlaGen) bindEffects(meta *tlaActionMeta, p *tlaSymPath, st *StmtIR) {
	if st == nil || st.Kind != StmtEffectsCall {
		return
	}
	if st.LocalName != "" && st.LocalName != "_" {
		if v, ok := meta.localByName[st.LocalName]; ok {
			bname := "v_" + v.name
			p.binders = append(p.binders, tlaBinder{name: bname, domain: v.domain.expr()})
			p.setEnv(v.name, bname)
		}
	}
	if st.ErrLocalName != "" && st.ErrLocalName != "_" {
		if v, ok := meta.localByName[st.ErrLocalName]; ok {
			bname := "v_" + v.name
			p.binders = append(p.binders, tlaBinder{name: bname, domain: "BOOLEAN"})
			p.setEnv(v.name, bname)
		}
	}
}

func (g *tlaGen) scheduleReminderPaths(p *tlaSymPath, name string) []*tlaSymPath {
	oldRem := tlaCurrentVar(p.env, "reminders")
	deadlineVar, tracked := g.deadlineVarByName[name]
	if !tracked {
		q := p.clone()
		q.setEnv("reminders", fmt.Sprintf("((%s) \\cup {%s})", oldRem, tlaQuote(name)))
		return []*tlaSymPath{q}
	}
	oldDeadline := tlaCurrentVar(p.env, deadlineVar)
	nextDeadline := fmt.Sprintf("(IF (%s = %s) THEN %s ELSE %s)",
		oldDeadline, tlaQuote("none"), tlaQuote("armed"), oldDeadline)
	// Scheduling passes guard against renewal after expiry; both registration
	// success and missing-reminder failure persist the same absolute deadline.
	guard := fmt.Sprintf("(%s /= %s)", oldDeadline, tlaQuote("expired"))
	registered := p.clone()
	registered.guards = append(registered.guards, guard)
	registered.setEnv(deadlineVar, nextDeadline)
	registered.setEnv("reminders", fmt.Sprintf("((%s) \\cup {%s})", oldRem, tlaQuote(name)))
	missing := p.clone()
	missing.guards = append(missing.guards, guard)
	missing.setEnv(deadlineVar, nextDeadline)
	missing.setEnv("reminders", oldRem)
	return []*tlaSymPath{registered, missing}
}

func (g *tlaGen) cancelReminderPath(p *tlaSymPath, name string) *tlaSymPath {
	oldRem := tlaCurrentVar(p.env, "reminders")
	p.setEnv("reminders", fmt.Sprintf("((%s) \\ {%s})", oldRem, tlaQuote(name)))
	if deadlineVar, tracked := g.deadlineVarByName[name]; tracked {
		p.setEnv(deadlineVar, tlaQuote("none"))
	}
	return p
}

func (g *tlaGen) applyCut(meta *tlaActionMeta, stage *StageIR, p *tlaSymPath) []*tlaSymPath {
	apply := func(q *tlaSymPath) []*tlaSymPath {
		switch stage.Cut {
		case CutEndOfTurn:
		case CutWakeSelf:
			if stage.CutStmt != nil && stage.CutStmt.Kind == StmtWakeSelf {
				if target, ok := g.metas[stage.CutStmt.TargetMethod]; ok && target.wakeVar != nil {
					q.setEnv(target.wakeVar.name, "TRUE")
				}
			}
		case CutScheduleReminder:
			if stage.CutStmt != nil && stage.CutStmt.ReminderName != "" {
				return g.scheduleReminderPaths(q, stage.CutStmt.ReminderName)
			}
		case CutCancelReminder:
			if stage.CutStmt != nil && stage.CutStmt.ReminderName != "" {
				return []*tlaSymPath{g.cancelReminderPath(q, stage.CutStmt.ReminderName)}
			}
		case CutEffectsCall:
			if stage.CutStmt != nil {
				g.bindEffects(meta, q, stage.CutStmt)
			}
		}
		return []*tlaSymPath{q}
	}
	if stage.CutGuard != nil {
		cond := g.translateExpr(meta, p.env, *stage.CutGuard)
		tp := p.clone()
		tp.guards = append(tp.guards, "("+cond+")")
		fp := p.clone()
		fp.guards = append(fp.guards, "(~("+cond+"))")
		return append(apply(tp), fp)
	}
	return apply(p)
}

func (g *tlaGen) renderEnvActions(b *strings.Builder) {
	g.envOpNames = append(g.envOpNames, "RetryHeadOutbox", "AckHeadOutbox", "SettleNetworkMsg")
	items := g.envAssignItems(map[string]string{
		"network": "(network \\cup {Head(outbox)})",
	})
	items = append([]string{"(Len(outbox) > 0)"}, items...)
	tlaWriteOp(b, "RetryHeadOutbox", items)

	ackItems := g.envAssignItems(map[string]string{
		"network": "(network \\cup {Head(outbox)})",
		"outbox":  "Tail(outbox)",
	})
	ackItems = append([]string{"(Len(outbox) > 0)"}, ackItems...)
	tlaWriteOp(b, "AckHeadOutbox", ackItems)

	settlePath := &tlaSymPath{
		guards:  []string{"(network /= {})"},
		binders: []tlaBinder{{name: "msg", domain: "network"}},
		env:     map[string]string{"network": "(network \\ {msg})"},
	}
	writeStr(b, "SettleNetworkMsg ==\n    ")
	writeStr(b, g.renderPath(nil, settlePath))
	writeStr(b, "\n\n")

	for _, fa := range g.fireActions {
		owner := g.metas[fa.owner]
		var guards []string
		if deadlineVar, tracked := g.deadlineVarByName[fa.reminder]; tracked {
			guards = append(guards, fmt.Sprintf("(%s = %s)", deadlineVar, tlaQuote("expired")))
		}
		guards = append(guards, fmt.Sprintf("(%s \\in reminders)", tlaQuote(fa.reminder)))
		if owner != nil {
			if owner.pcVar != nil {
				guards = append(guards, fmt.Sprintf("(%s = %s)", owner.pcVar.name, tlaQuote("IDLE")))
			}
			if owner.wakeVar != nil {
				guards = append(guards, fmt.Sprintf("(%s = FALSE)", owner.wakeVar.name))
			}
		}
		assigns := map[string]string{}
		if owner != nil && owner.wakeVar != nil {
			assigns[owner.wakeVar.name] = "TRUE"
		}
		fireItems := append([]string(nil), guards...)
		fireItems = append(fireItems, g.envAssignItems(assigns)...)
		tlaWriteOp(b, fa.opName, fireItems)
	}
	for _, reminder := range g.deadlineReminders {
		g.renderDeadlineActions(b, reminder)
	}
	for _, meta := range g.metaOrder {
		if meta.wakeVar == nil || meta.act.ReminderName == "" {
			continue
		}
		deadlineVar, tracked := g.deadlineVarByName[meta.act.ReminderName]
		if !tracked {
			continue
		}
		dropName := "DropWake_" + meta.act.Name
		wakeOp := meta.act.Name + "_Entry"
		if meta.act.Trigger == TriggerRPC {
			wakeOp = meta.act.Name + "_WakeDrain"
		}
		dropItems := []string{
			fmt.Sprintf("(%s = TRUE)", meta.wakeVar.name),
			fmt.Sprintf("(%s /= %s)", deadlineVar, tlaQuote("none")),
			fmt.Sprintf("(ENABLED %s)", wakeOp),
		}
		dropItems = append(dropItems, g.envAssignItems(map[string]string{meta.wakeVar.name: "FALSE"})...)
		tlaWriteOp(b, dropName, dropItems)
		g.dropOpNames = append(g.dropOpNames, dropName)
	}
	g.fairOpNames = append(g.fairOpNames, "AckHeadOutbox", "SettleNetworkMsg")
	g.fairOpNames = append(g.fairOpNames, g.actionFairOps...)
	g.fairOpNames = append(g.fairOpNames, g.fireOpNames...)
	g.fairOpNames = append(g.fairOpNames, g.deadlineOpNames...)
}

func (g *tlaGen) renderDeadlineActions(b *strings.Builder, reminder string) {
	deadlineVar, tracked := g.deadlineVarByName[reminder]
	if !tracked {
		return
	}
	ownerName, ok := g.reminderOwners[reminder]
	if !ok {
		return
	}
	owner := g.metas[ownerName]
	if owner == nil {
		return
	}
	suffix := strings.TrimPrefix(deadlineVar, "deadline_")
	expired := tlaQuote("expired")
	elapseName := "ElapseReminder_" + suffix
	elapseItems := []string{
		fmt.Sprintf("(%s = %s)", deadlineVar, tlaQuote("armed")),
	}
	elapseItems = append(elapseItems, g.envAssignItems(map[string]string{deadlineVar: expired})...)
	tlaWriteOp(b, elapseName, elapseItems)
	g.deadlineOpNames = append(g.deadlineOpNames, elapseName)

	ownerGuards := func() []string {
		var guards []string
		if owner.pcVar != nil {
			guards = append(guards, fmt.Sprintf("(%s = %s)", owner.pcVar.name, tlaQuote("IDLE")))
		}
		if owner.wakeVar != nil {
			guards = append(guards, fmt.Sprintf("(%s = FALSE)", owner.wakeVar.name))
		}
		return guards
	}
	rearmName := "RearmReminder_" + suffix
	rearmItems := []string{
		fmt.Sprintf("(%s = %s)", deadlineVar, tlaQuote("armed")),
		fmt.Sprintf("(~(%s \\in reminders))", tlaQuote(reminder)),
	}
	rearmItems = append(rearmItems, ownerGuards()...)
	rearmItems = append(rearmItems, g.envAssignItems(map[string]string{
		"reminders": fmt.Sprintf("((reminders) \\cup {%s})", tlaQuote(reminder)),
	})...)
	tlaWriteOp(b, rearmName, rearmItems)
	g.deadlineOpNames = append(g.deadlineOpNames, rearmName)

	if owner.wakeVar == nil {
		return
	}
	reconcileName := "ReconcileExpiredReminder_" + suffix
	reconcileItems := []string{
		fmt.Sprintf("(%s = %s)", deadlineVar, expired),
		fmt.Sprintf("(~(%s \\in reminders))", tlaQuote(reminder)),
	}
	reconcileItems = append(reconcileItems, ownerGuards()...)
	reconcileItems = append(reconcileItems, g.envAssignItems(map[string]string{owner.wakeVar.name: "TRUE"})...)
	tlaWriteOp(b, reconcileName, reconcileItems)
	g.deadlineOpNames = append(g.deadlineOpNames, reconcileName)
}

func (g *tlaGen) envAssignItems(assigns map[string]string) []string {
	var items []string
	for _, v := range g.vars {
		if expr, ok := assigns[v.name]; ok {
			items = append(items, fmt.Sprintf("(%s' = %s)", v.name, expr))
		} else {
			items = append(items, fmt.Sprintf("(UNCHANGED %s)", v.name))
		}
	}
	return items
}

func (g *tlaGen) renderIdlePredicates(b *strings.Builder) {
	var idle []string
	idle = append(idle, "(Len(outbox) = 0)")
	idle = append(idle, "(network = {})")
	for _, meta := range g.metaOrder {
		if meta.pcVar != nil {
			idle = append(idle, fmt.Sprintf("(%s = %s)", meta.pcVar.name, tlaQuote("IDLE")))
		}
		if meta.wakeVar != nil {
			idle = append(idle, fmt.Sprintf("(%s = FALSE)", meta.wakeVar.name))
		}
	}
	tlaWriteOp(b, "AllInternalIdle", idle)
	quiescent := []string{
		"(AllInternalIdle)",
		"(reminders = {})",
	}
	for _, reminder := range g.deadlineReminders {
		quiescent = append(quiescent, fmt.Sprintf("(%s = %s)", g.deadlineVarByName[reminder], tlaQuote("none")))
	}
	quiescent = append(quiescent, "(UNCHANGED vars)")
	tlaWriteOp(b, "QuiescentIdle", quiescent)
}

func (g *tlaGen) renderNext(b *strings.Builder) {
	writeStr(b, "Next ==\n")
	for _, name := range g.actionOps {
		writef(b, "    \\/ %s\n", name)
	}
	writeStr(b, "    \\/ RetryHeadOutbox\n")
	writeStr(b, "    \\/ AckHeadOutbox\n")
	writeStr(b, "    \\/ SettleNetworkMsg\n")
	for _, name := range g.fireOpNames {
		writef(b, "    \\/ %s\n", name)
	}
	for _, name := range g.deadlineOpNames {
		writef(b, "    \\/ %s\n", name)
	}
	for _, name := range g.dropOpNames {
		writef(b, "    \\/ %s\n", name)
	}
	writeStr(b, "    \\/ QuiescentIdle\n\n")
}

func (g *tlaGen) renderSpec(b *strings.Builder) {
	writeStr(b, "Spec ==\n")
	writeStr(b, "    /\\ Init\n")
	writeStr(b, "    /\\ [][Next]_vars\n")
	for _, name := range g.fairOpNames {
		writef(b, "    /\\ WF_vars(%s)\n", name)
	}
	for _, name := range g.strongFairOps {
		writef(b, "    /\\ SF_vars(%s)\n", name)
	}
	writeStr(b, "\n")
}

func (g *tlaGen) renderTypeOK(b *strings.Builder) {
	writeStr(b, "TypeOK ==\n")
	for _, v := range g.vars {
		switch v.name {
		case "outbox":
			if g.hasEmits {
				writef(b, "    /\\ ((outbox \\in Seq(OutboxMsg)) /\\ (Len(outbox) <= MaxOutbox))\n")
			} else {
				writeStr(b, "    /\\ (outbox = <<>>)\n")
			}
		case "network":
			if g.hasEmits {
				writeStr(b, "    /\\ (network \\subseteq OutboxMsg)\n")
			} else {
				writeStr(b, "    /\\ (network = {})\n")
			}
		case "reminders":
			writeStr(b, "    /\\ (reminders \\subseteq ReminderNames)\n")
		default:
			item := fmt.Sprintf("(%s \\in %s)", v.name, v.domain.expr())
			if info := g.ctrlInfoByVarName(v.name); info != nil && info.field.BoundName != "" {
				switch info.field.Kind {
				case FieldSeq:
					item = fmt.Sprintf("(%s \\in %s /\\ Len(%s) <= %s)", v.name, v.domain.expr(), v.name, info.field.BoundName)
				case FieldSet:
					item = fmt.Sprintf("(%s \\in %s /\\ Cardinality(%s) <= %s)", v.name, v.domain.expr(), v.name, info.field.BoundName)
				}
			}
			writef(b, "    /\\ %s\n", item)
		}
	}
	writeStr(b, "\n")
}

func (g *tlaGen) ctrlInfoByVarName(name string) *tlaCtrlInfo {
	for _, info := range g.ctrlOrder {
		if info.v.name == name {
			return info
		}
	}
	return nil
}

func (g *tlaGen) renderInvariants(b *strings.Builder) {
	for _, inv := range g.ir.Invariants {
		body := g.translateExpr(nil, nil, inv.Body)
		writef(b, "%s ==\n    %s\n\n", inv.Name, body)
	}
}

func (g *tlaGen) renderLiveness(b *strings.Builder) {
	for _, live := range g.ir.Liveness {
		premise := g.translateExpr(nil, nil, live.Premise)
		target := g.translateExpr(nil, nil, live.Target)
		writef(b, "%s ==\n    ((%s) ~> (%s))\n\n", live.Name, premise, target)
	}
}

func tlaLookupVar(env map[string]string, name string) string {
	if env != nil {
		if v, ok := env[name]; ok && v != "" {
			return v
		}
	}
	return name
}

func (g *tlaGen) translateExpr(meta *tlaActionMeta, env map[string]string, e ExprIR) string {
	switch e.Kind {
	case ExprLitString:
		return tlaQuote(e.StrVal)
	case ExprLitBool:
		if e.BoolVal {
			return "TRUE"
		}
		return "FALSE"
	case ExprLitInt:
		return strconv.FormatInt(e.IntVal, 10)
	case ExprLitNil:
		return "FALSE"
	case ExprEnumConst:
		val := e.StrVal
		if val == "" {
			val = e.Ident
		}
		return tlaQuote(val)
	case ExprCtrlField:
		return tlaLookupVar(env, snakeCase(e.Ident))
	case ExprReqField:
		if meta != nil {
			if v, ok := meta.reqByName[e.Ident]; ok {
				return tlaLookupVar(env, v.name)
			}
		}
		return tlaQuote("")
	case ExprLocalVar:
		if meta != nil {
			if v, ok := meta.localByName[e.Ident]; ok {
				return tlaLookupVar(env, v.name)
			}
		}
		return tlaSanitizeIdent(e.Ident)
	case ExprUnary:
		if len(e.Args) == 0 {
			return "FALSE"
		}
		return "~(" + g.translateExpr(meta, env, e.Args[0]) + ")"
	case ExprBinary:
		return g.translateBinary(meta, env, e)
	case ExprCallBuiltin:
		return g.translateBuiltin(meta, env, e)
	case ExprComposite:
		keys := make([]string, 0, len(e.Fields))
		for k := range e.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s |-> %s", k, g.translateExpr(meta, env, e.Fields[k])))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case ExprDuration:
		g.err = fmt.Errorf("specgen: Duration expression %q is not representable in TLA+", e.RawGo)
		return "0"
	default:
		g.err = fmt.Errorf("specgen: unsupported TLA+ expression kind %q", e.Kind)
		return "FALSE"
	}
}

func (g *tlaGen) translateBinary(meta *tlaActionMeta, env map[string]string, e ExprIR) string {
	if len(e.Args) < 2 {
		return "FALSE"
	}
	if e.Op == "==" || e.Op == "!=" {
		if e.Args[0].Kind == ExprLitNil {
			other := g.translateExpr(meta, env, e.Args[1])
			if e.Op == "==" {
				return "((" + other + ") = FALSE)"
			}
			return "((" + other + ") = TRUE)"
		}
		if e.Args[1].Kind == ExprLitNil {
			other := g.translateExpr(meta, env, e.Args[0])
			if e.Op == "==" {
				return "((" + other + ") = FALSE)"
			}
			return "((" + other + ") = TRUE)"
		}
	}
	op := e.Op
	switch op {
	case "==":
		op = "="
	case "!=":
		op = "/="
	case "&&":
		op = "/\\"
	case "||":
		op = "\\/"
	}
	left := g.translateExpr(meta, env, e.Args[0])
	right := g.translateExpr(meta, env, e.Args[1])
	return fmt.Sprintf("(%s %s %s)", left, op, right)
}

func (g *tlaGen) translateBuiltin(meta *tlaActionMeta, env map[string]string, e ExprIR) string {
	arg := func(i int) string {
		if i < 0 || i >= len(e.Args) {
			return `""`
		}
		return g.translateExpr(meta, env, e.Args[i])
	}
	switch e.Builtin {
	case "SeqLen":
		return fmt.Sprintf("Len(%s)", arg(0))
	case "SeqAppend":
		return fmt.Sprintf("Append(%s, %s)", arg(0), arg(1))
	case "SeqPrepend":
		return fmt.Sprintf("((<<%s>>) \\o %s)", arg(0), arg(1))
	case "SeqRemove":
		return fmt.Sprintf("(SelectSeq(%s, LAMBDA sv : sv /= %s))", arg(0), arg(1))
	case "SeqHead":
		return fmt.Sprintf("Head(%s)", arg(0))
	case "SeqTail":
		return fmt.Sprintf("Tail(%s)", arg(0))
	case "SeqHas":
		seq := arg(0)
		item := arg(1)
		if isTLASimpleIdent(seq) {
			return fmt.Sprintf("(\\E i \\in DOMAIN %s : %s[i] = %s)", seq, seq, item)
		}
		return fmt.Sprintf("(LET sq == %s IN (\\E i \\in DOMAIN sq : sq[i] = %s))", seq, item)
	case "SetHas":
		return fmt.Sprintf("(%s \\in %s)", arg(1), arg(0))
	case "SetLen":
		return fmt.Sprintf("Cardinality(%s)", arg(0))
	case "SetPeek":
		return fmt.Sprintf("(CHOOSE peekElem \\in %s : TRUE)", arg(0))
	case "MapGet":
		mp := arg(0)
		key := arg(1)
		if isTLASimpleIdent(mp) {
			return fmt.Sprintf("(%s[%s])", mp, key)
		}
		return fmt.Sprintf("(LET mp == %s IN mp[%s])", mp, key)
	case "PinID":
		return arg(0)
	case "Implies":
		return fmt.Sprintf("((%s) => (%s))", arg(0), arg(1))
	case "OutboxEmpty":
		return "(Len(outbox) = 0)"
	case "DomainResp":
		g.err = fmt.Errorf("specgen: DomainResp is not supported in TLA+ expressions")
		return "FALSE"
	default:
		g.err = fmt.Errorf("specgen: unsupported TLA+ builtin %q", e.Builtin)
		return "FALSE"
	}
}

func isTLASimpleIdent(s string) bool {
	return regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(s)
}
