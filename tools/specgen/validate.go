package specgen

import (
	"fmt"
	"strconv"
	"strings"
)

func specDiag(file string, line, col int, code, format string, args ...any) error {
	if line <= 0 {
		line = 1
	}
	if col <= 0 {
		col = 1
	}
	return fmt.Errorf("%s:%d:%d: [%s] %s", file, line, col, code, fmt.Sprintf(format, args...))
}

// ValidateIR enforces [SPEC001] through [SPEC007] on a parsed ActorSpecIR.
func ValidateIR(ir *ActorSpecIR) error {
	if ir == nil {
		return fmt.Errorf("specgen: nil ActorSpecIR")
	}
	if err := validateCtrlAndBounds(ir); err != nil { // [SPEC001]
		return err
	}
	if err := validateSwitches(ir); err != nil { // [SPEC003]
		return err
	}
	if err := validateQueryReadOnlyIR(ir); err != nil { // [SPEC004]
		return err
	}
	if err := validateEmits(ir); err != nil { // [SPEC005]
		return err
	}
	if err := validateNestingAndReentry(ir); err != nil { // [SPEC006]
		return err
	}
	return validateBindings(ir) // [SPEC007]
}

func validateBounds(ir *ActorSpecIR) (map[string]*BoundIR, error) {
	bounds := make(map[string]*BoundIR, len(ir.Bounds))
	for i := range ir.Bounds {
		b := &ir.Bounds[i]
		if b.Name == "" {
			return nil, specDiag(ir.File, b.Line, 1, "SPEC001", "bound declaration missing name")
		}
		if _, dup := bounds[b.Name]; dup {
			return nil, specDiag(ir.File, b.Line, 1, "SPEC001", "duplicate bound %q", b.Name)
		}
		hasSet := len(b.Values) > 0
		if b.IsIntRange && hasSet {
			return nil, specDiag(ir.File, b.Line, 1, "SPEC001", "bound %q must declare either int or set, not both", b.Name)
		}
		if !b.IsIntRange && !hasSet {
			return nil, specDiag(ir.File, b.Line, 1, "SPEC001", "bound %q must declare a non-empty int or set", b.Name)
		}
		if b.IsIntRange && b.MaxInt < 0 {
			return nil, specDiag(ir.File, b.Line, 1, "SPEC001", "bound %q has negative int max", b.Name)
		}
		bounds[b.Name] = b
	}
	return bounds, nil
}

func validateCtrlAndBounds(ir *ActorSpecIR) error {
	if ir.ActorType == "" {
		return specDiag(ir.File, 1, 1, "SPEC001", "actor_spec directive requires actor_type")
	}
	bounds, err := validateBounds(ir)
	if err != nil {
		return err
	}
	enums := make(map[string]*EnumIR, len(ir.Enums))
	for i := range ir.Enums {
		e := &ir.Enums[i]
		if e.Name == "" {
			return specDiag(ir.File, e.Line, 1, "SPEC001", "enum declaration missing name")
		}
		if e.Underlying != "string" {
			return specDiag(ir.File, e.Line, 1, "SPEC001", "enum %s must have underlying string", e.Name)
		}
		enums[e.Name] = e
	}
	for i := range ir.CtrlFields {
		if err := validateCtrlField(ir, &ir.CtrlFields[i], enums, bounds); err != nil {
			return err
		}
	}
	if line, col, ok := firstEmitPos(ir.Actions); ok {
		b, exists := bounds["MaxOutbox"]
		if !exists || !b.IsIntRange {
			return specDiag(ir.File, line, col, "SPEC001", "s.Emit requires integer bound MaxOutbox to be declared")
		}
	}
	return nil
}

func validateCtrlField(ir *ActorSpecIR, f *CtrlFieldIR, enums map[string]*EnumIR, bounds map[string]*BoundIR) error {
	switch f.Kind {
	case FieldScalar:
		return validateScalarField(ir, f, enums, bounds)
	case FieldSet, FieldSeq:
		if f.DefaultExpr != "" {
			return specDiag(ir.File, f.Line, f.Col, "SPEC001", "default is only supported on scalar fields")
		}
		if !strings.HasPrefix(f.GoType, "[]") {
			return specDiag(ir.File, f.Line, f.Col, "SPEC001", "container field %s must use a slice []T, not %q", f.Name, f.GoType)
		}
		if !isSupportedScalarType(f.ElemGoType, enums) {
			return specDiag(ir.File, f.Line, f.Col, "SPEC001", "container field %s has unsupported element type %q", f.Name, f.ElemGoType)
		}
		if f.BoundName == "" {
			return specDiag(ir.File, f.Line, f.Col, "SPEC001", "container field %s must declare //tla:bound", f.Name)
		}
		b, ok := bounds[f.BoundName]
		if !ok {
			return specDiag(ir.File, f.Line, f.Col, "SPEC001", "field %s references undeclared bound %q", f.Name, f.BoundName)
		}
		if f.Kind == FieldSeq {
			if !b.IsIntRange {
				return specDiag(ir.File, f.Line, f.Col, "SPEC001", "sequence field %s must use an int length bound, got %q", f.Name, b.Name)
			}
		} else if err := checkBoundKind(ir, f, b, f.ElemGoType, enums); err != nil {
			return err
		}
		return nil
	case FieldMap:
		return validateMapField(ir, f, enums, bounds)
	default:
		return specDiag(ir.File, f.Line, f.Col, "SPEC001", "field %s has unsupported kind %q", f.Name, f.Kind)
	}
}

func checkBoundKind(ir *ActorSpecIR, f *CtrlFieldIR, b *BoundIR, typ string, enums map[string]*EnumIR) error {
	if isIntScalarType(typ) {
		if !b.IsIntRange {
			return specDiag(ir.File, f.Line, f.Col, "SPEC001", "field %s value type %q must use an int bound, got %q", f.Name, typ, b.Name)
		}
		return nil
	}
	if b.IsIntRange {
		return specDiag(ir.File, f.Line, f.Col, "SPEC001", "field %s value type %q must use a set bound, got int bound %q", f.Name, typ, b.Name)
	}
	return nil
}

func validateScalarField(ir *ActorSpecIR, f *CtrlFieldIR, enums map[string]*EnumIR, bounds map[string]*BoundIR) error {
	if !isSupportedScalarType(f.GoType, enums) {
		return specDiag(ir.File, f.Line, f.Col, "SPEC001", "control field %s has unsupported scalar type %q", f.Name, f.GoType)
	}
	if f.DefaultExpr == "" {
		return specDiag(ir.File, f.Line, f.Col, "SPEC001", "scalar field %s must declare //erya:default", f.Name)
	}
	if err := validateDefaultLiteral(ir.File, f, enums); err != nil {
		return err
	}
	if isIntScalarType(f.GoType) {
		if f.BoundName == "" {
			return specDiag(ir.File, f.Line, f.Col, "SPEC001", "integer field %s must declare //tla:bound", f.Name)
		}
		b, ok := bounds[f.BoundName]
		if !ok {
			return specDiag(ir.File, f.Line, f.Col, "SPEC001", "field %s references undeclared bound %q", f.Name, f.BoundName)
		}
		if !b.IsIntRange {
			return specDiag(ir.File, f.Line, f.Col, "SPEC001", "integer field %s must use an int bound, got %q", f.Name, f.BoundName)
		}
		n, err := strconv.ParseInt(f.DefaultExpr, 10, 64)
		if err != nil || n < 0 || n > int64(b.MaxInt) {
			return specDiag(ir.File, f.Line, f.Col, "SPEC001", "integer field %s default %q must be within bound %s [0,%d]", f.Name, f.DefaultExpr, b.Name, b.MaxInt)
		}
	} else if f.BoundName != "" {
		b, ok := bounds[f.BoundName]
		if !ok {
			return specDiag(ir.File, f.Line, f.Col, "SPEC001", "field %s references undeclared bound %q", f.Name, f.BoundName)
		}
		if err := checkBoundKind(ir, f, b, f.GoType, enums); err != nil {
			return err
		}
	}
	return nil
}

func validateMapField(ir *ActorSpecIR, f *CtrlFieldIR, enums map[string]*EnumIR, bounds map[string]*BoundIR) error {
	if f.DefaultExpr != "" {
		return specDiag(ir.File, f.Line, f.Col, "SPEC001", "default is only supported on scalar fields")
	}
	if !isStringKeyType(f.KeyGoType, enums) {
		return specDiag(ir.File, f.Line, f.Col, "SPEC001", "map field %s has unsupported key type %q", f.Name, f.KeyGoType)
	}
	if !isSupportedScalarType(f.ElemGoType, enums) {
		return specDiag(ir.File, f.Line, f.Col, "SPEC001", "map field %s has unsupported value type %q", f.Name, f.ElemGoType)
	}
	if !strings.HasPrefix(f.GoType, "map[") {
		return specDiag(ir.File, f.Line, f.Col, "SPEC001", "map field %s must be a Go map type, not %q", f.Name, f.GoType)
	}
	if f.BoundName == "" || f.ValBoundName == "" {
		return specDiag(ir.File, f.Line, f.Col, "SPEC001", "map field %s must declare //tla:domain=KeyBound->ValBound with both bounds", f.Name)
	}
	kb, ok := bounds[f.BoundName]
	if !ok {
		return specDiag(ir.File, f.Line, f.Col, "SPEC001", "field %s references undeclared bound %q", f.Name, f.BoundName)
	}
	vb, ok := bounds[f.ValBoundName]
	if !ok {
		return specDiag(ir.File, f.Line, f.Col, "SPEC001", "field %s references undeclared bound %q", f.Name, f.ValBoundName)
	}
	if err := checkBoundKind(ir, f, kb, f.KeyGoType, enums); err != nil {
		return err
	}
	if err := checkBoundKind(ir, f, vb, f.ElemGoType, enums); err != nil {
		return err
	}
	return nil
}

func isSupportedScalarType(t string, enums map[string]*EnumIR) bool {
	if _, ok := enums[t]; ok {
		return true
	}
	switch t {
	case "string", "bool", "int", "int64", "uint64":
		return true
	}
	return false
}

func isIntScalarType(t string) bool {
	return t == "int" || t == "int64" || t == "uint64"
}

func isStringKeyType(t string, enums map[string]*EnumIR) bool {
	if t == "string" {
		return true
	}
	_, ok := enums[t]
	return ok
}

func validateDefaultLiteral(file string, f *CtrlFieldIR, enums map[string]*EnumIR) error {
	d := f.DefaultExpr
	if enum, ok := enums[f.GoType]; ok {
		lit, err := strconv.Unquote(d)
		if err != nil {
			return specDiag(file, f.Line, f.Col, "SPEC001", "enum field %s default %q must be a quoted enum literal", f.Name, d)
		}
		for _, v := range enum.Values {
			if v.Literal == lit {
				return nil
			}
		}
		return specDiag(file, f.Line, f.Col, "SPEC001", "enum field %s default %q is not a value of %s", f.Name, d, enum.Name)
	}
	switch f.GoType {
	case "string":
		if d == "empty" {
			return nil
		}
		if _, err := strconv.Unquote(d); err != nil {
			return specDiag(file, f.Line, f.Col, "SPEC001", "string field %s default %q is not a quoted string literal", f.Name, d)
		}
	case "bool":
		if d != "true" && d != "false" {
			return specDiag(file, f.Line, f.Col, "SPEC001", "bool field %s default %q must be true or false", f.Name, d)
		}
	case "int", "int64":
		if _, err := strconv.ParseInt(d, 10, 64); err != nil {
			return specDiag(file, f.Line, f.Col, "SPEC001", "int field %s default %q is not an integer", f.Name, d)
		}
	case "uint64":
		if _, err := strconv.ParseUint(d, 10, 64); err != nil {
			return specDiag(file, f.Line, f.Col, "SPEC001", "uint64 field %s default %q is not an unsigned integer", f.Name, d)
		}
	}
	return nil
}

func firstEmitPos(actions []ActionIR) (int, int, bool) {
	for i := range actions {
		for j := range actions[i].Stages {
			stage := &actions[i].Stages[j]
			found := false
			line, col := 0, 0
			err := walkStmts(stage.Stmts, func(st *StmtIR) error {
				if !found && st.Kind == StmtEmit {
					found = true
					line, col = st.Line, st.Col
				}
				return nil
			})
			if err != nil {
				continue
			}
			if found {
				return line, col, true
			}
		}
	}
	return 0, 0, false
}

func walkStmts(stmts []StmtIR, fn func(*StmtIR) error) error {
	for i := range stmts {
		st := &stmts[i]
		if err := fn(st); err != nil {
			return err
		}
		if st.Kind == StmtIf {
			if err := walkStmts(st.ThenStmts, fn); err != nil {
				return err
			}
			if err := walkStmts(st.ElseStmts, fn); err != nil {
				return err
			}
		}
		if st.Kind == StmtDomainEvalSwitch {
			for j := range st.Cases {
				if err := walkStmts(st.Cases[j].Stmts, fn); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func walkActionStmts(ir *ActorSpecIR, fn func(st *StmtIR) error) error {
	for i := range ir.Actions {
		for j := range ir.Actions[i].Stages {
			stage := &ir.Actions[i].Stages[j]
			if err := walkStmts(stage.Stmts, fn); err != nil {
				return err
			}
			if stage.CutStmt != nil {
				if err := fn(stage.CutStmt); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func validateSwitches(ir *ActorSpecIR) error {
	enums := make(map[string]*EnumIR, len(ir.Enums))
	for i := range ir.Enums {
		enums[ir.Enums[i].Name] = &ir.Enums[i]
	}
	return walkActionStmts(ir, func(st *StmtIR) error {
		if st.Kind != StmtDomainEvalSwitch {
			return nil
		}
		return validateEvalSwitch(ir, st, enums)
	})
}

func validateEvalSwitch(ir *ActorSpecIR, st *StmtIR, enums map[string]*EnumIR) error {
	enum, ok := enums[st.OutcomeType]
	if !ok {
		return specDiag(ir.File, st.Line, st.Col, "SPEC003", "switch outcome enum %q is not declared", st.OutcomeType)
	}
	expected := make(map[string]string, len(enum.Values))
	for _, v := range enum.Values {
		expected[v.ConstName] = v.Literal
	}
	seen := make(map[string]bool, len(st.Cases))
	for i := range st.Cases {
		c := &st.Cases[i]
		if c.OutcomeConst == "" {
			return specDiag(ir.File, c.Line, 1, "SPEC003", "switch case missing outcome constant")
		}
		if seen[c.OutcomeConst] {
			return specDiag(ir.File, c.Line, 1, "SPEC003", "duplicate outcome case %q", c.OutcomeConst)
		}
		literal, ok := expected[c.OutcomeConst]
		if !ok {
			return specDiag(ir.File, c.Line, 1, "SPEC003", "case %q is not a constant of %s", c.OutcomeConst, enum.Name)
		}
		if c.OutcomeLiteral != "" && c.OutcomeLiteral != literal {
			return specDiag(ir.File, c.Line, 1, "SPEC003", "case %q literal %q does not match %q", c.OutcomeConst, c.OutcomeLiteral, literal)
		}
		seen[c.OutcomeConst] = true
	}
	for _, v := range enum.Values {
		if !seen[v.ConstName] {
			return specDiag(ir.File, st.Line, st.Col, "SPEC003", "switch on %s does not cover outcome %s", enum.Name, v.ConstName)
		}
	}
	return nil
}

func isMutationKind(k StmtKind) bool {
	switch k {
	case StmtAssignCtrl, StmtSetAdd, StmtSetDel, StmtMapSet, StmtEmit, StmtDomainEvalSwitch:
		return true
	}
	return false
}

func isForbiddenQueryKind(k StmtKind) bool {
	switch k {
	case StmtAssignCtrl, StmtSetAdd, StmtSetDel, StmtMapSet, StmtEmit, StmtWakeSelf,
		StmtScheduleReminder, StmtCancelReminder, StmtEffectsCall:
		return true
	}
	return false
}

func validateQueryReadOnlyIR(ir *ActorSpecIR) error {
	for i := range ir.Actions {
		act := &ir.Actions[i]
		if !act.Query {
			continue
		}
		for j := range act.Stages {
			err := walkStmts(act.Stages[j].Stmts, func(st *StmtIR) error {
				if isForbiddenQueryKind(st.Kind) {
					return specDiag(ir.File, st.Line, st.Col, "SPEC004", "query action %s must not perform %s", act.Name, st.Kind)
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func validateEmits(ir *ActorSpecIR) error {
	return walkActionStmts(ir, func(st *StmtIR) error {
		if st.Kind != StmtEmit {
			return nil
		}
		spaceProjection := ir.ActorType == "SpaceActor" && st.EmitActor == "SpaceActor" &&
			st.EmitBoundary == "SYMLINK_PROJECTION"
		if st.EmitActor == ir.ActorType && !spaceProjection {
			return specDiag(ir.File, st.Line, st.Col, "SPEC005", "s.Emit targetActor %q equals self ActorType; use s.WakeSelf", st.EmitActor)
		}
		for _, kv := range st.EmitPayload {
			if kv.Key == "" {
				return specDiag(ir.File, st.Line, st.Col, "SPEC005", "s.Emit payload key must be a non-empty string literal")
			}
		}
		return nil
	})
}

func isCutKind(k StmtKind) bool {
	switch k {
	case StmtEffectsCall, StmtWakeSelf, StmtScheduleReminder, StmtCancelReminder:
		return true
	}
	return false
}

func validateNestedCutStmts(ir *ActorSpecIR, stmts []StmtIR, nested bool) error {
	for i := range stmts {
		st := &stmts[i]
		if nested && isCutKind(st.Kind) {
			return specDiag(ir.File, st.Line, st.Col, "SPEC006", "%s is only allowed at a top-level stage cut point", st.Kind)
		}
		if st.Kind == StmtIf {
			if err := validateNestedCutStmts(ir, st.ThenStmts, true); err != nil {
				return err
			}
			if err := validateNestedCutStmts(ir, st.ElseStmts, true); err != nil {
				return err
			}
		}
		if st.Kind == StmtDomainEvalSwitch {
			for j := range st.Cases {
				if err := validateNestedCutStmts(ir, st.Cases[j].Stmts, true); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func validateNestingAndReentry(ir *ActorSpecIR) error {
	for i := range ir.Actions {
		act := &ir.Actions[i]
		if err := validateActionNesting(ir, act); err != nil {
			return err
		}
	}
	return nil
}

func validateActionNesting(ir *ActorSpecIR, act *ActionIR) error {
	for k := range act.Stages {
		if err := validateNestedCutStmts(ir, act.Stages[k].Stmts, false); err != nil {
			return err
		}
		if k+1 >= len(act.Stages) {
			continue
		}
		if act.Stages[k].Cut != CutEffectsCall {
			continue
		}
		next := &act.Stages[k+1]
		if !stageHasMutation(next) || len(next.Stmts) == 0 {
			continue
		}
		if next.Stmts[0].Kind != StmtRequire {
			first := &next.Stmts[0]
			return specDiag(ir.File, first.Line, first.Col, "SPEC006",
				"stage after EffectsCall must begin with s.Require reentry guard, got %s", first.Kind)
		}
	}
	return nil
}

func stageHasMutation(stage *StageIR) bool {
	mutated := false
	_ = walkStmts(stage.Stmts, func(st *StmtIR) error {
		if isMutationKind(st.Kind) {
			mutated = true
		}
		return nil
	})
	return mutated
}

func validateBindings(ir *ActorSpecIR) error {
	nonQuery := make(map[string]bool, len(ir.Actions))
	reminders := make(map[string]bool, len(ir.Actions))
	for i := range ir.Actions {
		act := &ir.Actions[i]
		if !act.Query {
			nonQuery[act.Name] = true
			if act.ReminderName != "" {
				reminders[act.ReminderName] = true
			}
		}
	}
	return walkActionStmts(ir, func(st *StmtIR) error {
		switch st.Kind {
		case StmtWakeSelf:
			if st.TargetMethod == "" || !nonQuery[st.TargetMethod] {
				return specDiag(ir.File, st.Line, st.Col, "SPEC007", "WakeSelf target %q must be a declared query=false rpc action", st.TargetMethod)
			}
		case StmtScheduleReminder:
			name := st.ReminderName
			if name == "" {
				return specDiag(ir.File, st.Line, st.Col, "SPEC007", "ScheduleReminder requires a non-empty reminder name")
			}
			if name == ir.AckReminderName {
				return nil
			}
			if !reminders[name] {
				return specDiag(ir.File, st.Line, st.Col, "SPEC007", "ScheduleReminder %q has no //erya:rpc reminder=%s action", name, name)
			}
		case StmtCancelReminder:
			name := st.ReminderName
			if name == "" {
				return specDiag(ir.File, st.Line, st.Col, "SPEC007", "CancelReminder requires a non-empty reminder name")
			}
			if name == ir.AckReminderName {
				return nil
			}
			if !reminders[name] {
				return specDiag(ir.File, st.Line, st.Col, "SPEC007", "CancelReminder %q has no //erya:rpc reminder=%s action", name, name)
			}
		}
		return nil
	})
}
