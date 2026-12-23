package specgen

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// ComposeIR is the declarative cross-actor joint specification parsed from a
// //erya:compose source file.
type ComposeIR struct {
	File        string
	Name        string
	MaxInFlight int
	Members     []ComposeActorRef
	Channels    []ComposeChannel
}

// ComposeActorRef binds a compose member name to its validated ActorSpecIR.
type ComposeActorRef struct {
	Name     string
	SpecPath string
	Line     int
	Spec     *ActorSpecIR
}

// ComposeChannel declares one cross-actor outbox handoff channel.
type ComposeChannel struct {
	Name     string
	From     string
	To       string
	Boundary string
	Method   string
	Line     int
}

// LoadAndValidateCompose parses and fail-closed validates a compose contract.
func LoadAndValidateCompose(composeFile string) (*ComposeIR, error) {
	//nolint:gosec // G304: composeFile is the explicit compose contract path supplied by the caller.
	data, err := os.ReadFile(composeFile)
	if err != nil {
		return nil, specDiag(composeFile, 1, 1, "SPEC007", "cannot read compose file: %v", err)
	}
	ir, err := parseComposeFile(composeFile, string(data))
	if err != nil {
		return nil, err
	}
	if err := resolveComposeMembers(ir); err != nil {
		return nil, err
	}
	if err := validateComposeChannels(ir); err != nil {
		return nil, err
	}
	if err := validateComposeContractRequirements(ir); err != nil {
		return nil, err
	}
	return ir, nil
}

type composeParser struct {
	file               string
	ir                 *ComposeIR
	memberNames        map[string]int
	channelNames       map[string]int
	normalizedChannels map[string]int
	haveCompose        bool
}

func parseComposeFile(file, content string) (*ComposeIR, error) {
	p := &composeParser{
		file:               file,
		ir:                 &ComposeIR{File: file},
		memberNames:        map[string]int{},
		channelNames:       map[string]int{},
		normalizedChannels: map[string]int{},
	}
	fset := token.NewFileSet()
	src := fset.AddFile(file, fset.Base(), len(content))
	var sc scanner.Scanner
	var scanErr error
	sc.Init(src, []byte(content), func(pos token.Position, msg string) {
		if scanErr != nil {
			return
		}
		line := pos.Line
		if line <= 0 {
			line = 1
		}
		scanErr = specDiag(file, line, 1, "SPEC007", "compose source scanner error: %s", msg)
	}, scanner.ScanComments)

	for {
		pos, tok, lit := sc.Scan()
		if tok == token.EOF {
			break
		}
		if tok != token.COMMENT || !strings.HasPrefix(lit, "//") {
			continue
		}
		lineNo := fset.Position(pos).Line
		comment := strings.TrimSuffix(lit, "\r")
		fields := directiveFields(strings.TrimPrefix(comment, "//"))
		if err := p.processDirective(fields, lineNo); err != nil {
			return nil, err
		}
	}
	if scanErr != nil {
		return nil, scanErr
	}
	if err := p.finalize(); err != nil {
		return nil, err
	}
	return p.ir, nil
}

func (p *composeParser) processDirective(fields []string, lineNo int) error {
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "erya:") {
		return nil
	}
	switch fields[0] {
	case "erya:compose":
		return p.handleCompose(fields[1:], lineNo)
	case "erya:member":
		return p.handleMember(fields[1:], lineNo)
	case "erya:channel":
		return p.handleChannel(fields[1:], lineNo)
	default:
		return specDiag(p.file, lineNo, 1, "SPEC007", "unknown compose directive %q", fields[0])
	}
}

func (p *composeParser) handleCompose(fields []string, lineNo int) error {
	if p.haveCompose {
		return specDiag(p.file, lineNo, 1, "SPEC007", "duplicate erya:compose directive")
	}
	p.haveCompose = true
	return parseComposeDirective(p.ir, fields, lineNo)
}

func (p *composeParser) handleMember(fields []string, lineNo int) error {
	member, err := parseMemberDirective(p.file, fields, lineNo)
	if err != nil {
		return err
	}
	if prev, dup := p.memberNames[member.Name]; dup {
		return specDiag(p.file, lineNo, 1, "SPEC007", "duplicate member name %q (first declared on line %d)", member.Name, prev)
	}
	p.memberNames[member.Name] = lineNo
	p.ir.Members = append(p.ir.Members, member)
	return nil
}

func (p *composeParser) handleChannel(fields []string, lineNo int) error {
	channel, err := parseChannelDirective(p.file, fields, lineNo)
	if err != nil {
		return err
	}
	if prev, dup := p.channelNames[channel.Name]; dup {
		return specDiag(p.file, lineNo, 1, "SPEC007", "duplicate channel name %q (first declared on line %d)", channel.Name, prev)
	}
	if !composeIdentRE.MatchString(channel.Name) {
		return specDiag(p.file, lineNo, 1, "SPEC007", "invalid channel name %q", channel.Name)
	}
	normalized := composeChannelID(channel.Name)
	if prev, dup := p.normalizedChannels[normalized]; dup {
		return specDiag(p.file, lineNo, 1, "SPEC007",
			"channel %q normalizes to colliding TLA identifier %q (first declared on line %d)", channel.Name, normalized, prev)
	}
	p.channelNames[channel.Name] = lineNo
	p.normalizedChannels[normalized] = lineNo
	p.ir.Channels = append(p.ir.Channels, channel)
	return nil
}

func (p *composeParser) finalize() error {
	if !p.haveCompose {
		return specDiag(p.file, 1, 1, "SPEC007", "missing erya:compose directive")
	}
	if len(p.ir.Members) == 0 {
		return specDiag(p.file, 1, 1, "SPEC007", "compose must declare at least one member")
	}
	if len(p.ir.Channels) == 0 {
		return specDiag(p.file, 1, 1, "SPEC007", "compose must declare at least one channel")
	}
	return nil
}

func parseComposeDirective(ir *ComposeIR, tokens []string, line int) error {
	vals, err := parseComposeKV(ir.File, line, tokens, map[string]bool{"name": true, "max_in_flight": true})
	if err != nil {
		return err
	}
	if vals["name"] == "" {
		return specDiag(ir.File, line, 1, "SPEC007", "erya:compose requires name")
	}
	if vals["max_in_flight"] == "" {
		return specDiag(ir.File, line, 1, "SPEC007", "erya:compose requires max_in_flight")
	}
	maxInFlight, convErr := strconv.Atoi(vals["max_in_flight"])
	if convErr != nil || maxInFlight <= 0 {
		return specDiag(ir.File, line, 1, "SPEC007", "erya:compose max_in_flight must be a positive integer, got %q", vals["max_in_flight"])
	}
	ir.Name = vals["name"]
	ir.MaxInFlight = maxInFlight
	return nil
}

func parseMemberDirective(file string, tokens []string, line int) (ComposeActorRef, error) {
	vals, err := parseComposeKV(file, line, tokens, map[string]bool{"name": true, "spec": true})
	if err != nil {
		return ComposeActorRef{}, err
	}
	if vals["name"] == "" || vals["spec"] == "" {
		return ComposeActorRef{}, specDiag(file, line, 1, "SPEC007", "erya:member requires name and spec")
	}
	return ComposeActorRef{Name: vals["name"], SpecPath: vals["spec"], Line: line}, nil
}

func parseChannelDirective(file string, tokens []string, line int) (ComposeChannel, error) {
	allowed := map[string]bool{"name": true, "from": true, "to": true, "boundary": true, "method": true}
	vals, err := parseComposeKV(file, line, tokens, allowed)
	if err != nil {
		return ComposeChannel{}, err
	}
	for _, key := range []string{"name", "from", "to", "boundary", "method"} {
		if vals[key] == "" {
			return ComposeChannel{}, specDiag(file, line, 1, "SPEC007", "erya:channel requires %s", key)
		}
	}
	return ComposeChannel{
		Name:     vals["name"],
		From:     vals["from"],
		To:       vals["to"],
		Boundary: vals["boundary"],
		Method:   vals["method"],
		Line:     line,
	}, nil
}

func parseComposeKV(file string, line int, tokens []string, allowed map[string]bool) (map[string]string, error) {
	vals := make(map[string]string, len(tokens))
	for _, tok := range tokens {
		key, raw, ok := strings.Cut(tok, "=")
		if !ok || key == "" {
			return nil, specDiag(file, line, 1, "SPEC007", "malformed compose directive token %q (expected key=value)", tok)
		}
		if !allowed[key] {
			return nil, specDiag(file, line, 1, "SPEC007", "unknown compose directive field %q", key)
		}
		if _, dup := vals[key]; dup {
			return nil, specDiag(file, line, 1, "SPEC007", "duplicate compose directive field %q", key)
		}
		value, err := composeDirectiveValue(raw)
		if err != nil {
			return nil, specDiag(file, line, 1, "SPEC007", "invalid value for %q: %v", key, err)
		}
		vals[key] = value
	}
	return vals, nil
}

func composeDirectiveValue(raw string) (string, error) {
	if strings.HasPrefix(raw, "\"") {
		value, err := strconv.Unquote(raw)
		if err != nil {
			return "", fmt.Errorf("unterminated or invalid quoted string")
		}
		return value, nil
	}
	if strings.Contains(raw, "\"") {
		return "", fmt.Errorf("unexpected quote in unquoted value")
	}
	return raw, nil
}

var composeMemberSpecCache sync.Map

func loadValidatedMemberSpecCached(specPath string) (*ActorSpecIR, error) {
	key, ok := specDirContentKey(specPath)
	if ok {
		if cached, hit := composeMemberSpecCache.Load(key); hit {
			if ir, valid := cached.(*ActorSpecIR); valid {
				return ir, nil
			}
		}
	}
	spec, err := LoadAndValidate(specPath)
	if err != nil {
		return nil, err
	}
	if ok {
		composeMemberSpecCache.Store(key, spec)
	}
	return spec, nil
}

func specDirContentKey(specPath string) (string, bool) {
	absPath, err := filepath.Abs(specPath)
	if err != nil {
		return "", false
	}
	dir := filepath.Dir(absPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	var goFiles []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") {
			goFiles = append(goFiles, e.Name())
		}
	}
	sort.Strings(goFiles)
	h := sha256.New()
	_, _ = h.Write([]byte(absPath))
	_, _ = h.Write([]byte{0})
	for _, name := range goFiles {
		//nolint:gosec // G304: name comes from os.ReadDir on the spec's own directory.
		data, readErr := os.ReadFile(filepath.Join(dir, name))
		if readErr != nil {
			return "", false
		}
		_, _ = h.Write([]byte(name))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(data)
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

func resolveComposeMembers(ir *ComposeIR) error {
	composeDir := filepath.Dir(ir.File)
	repoRoot := findComposeRepoRoot(composeDir)
	if repoRoot == "" {
		repoRoot = findComposeRepoRoot(".")
	}
	specs := make([]*ActorSpecIR, len(ir.Members))
	errs := make([]error, len(ir.Members))
	var wg sync.WaitGroup
	for i := range ir.Members {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			member := ir.Members[idx]
			specPath := resolveComposeSpecPath(member.SpecPath, composeDir, repoRoot)
			spec, err := loadValidatedMemberSpecCached(specPath)
			if err != nil {
				errs[idx] = specDiag(ir.File, member.Line, 1, "SPEC007", "member %q spec %q failed validation: %v", member.Name, member.SpecPath, err)
				return
			}
			specs[idx] = spec
		}(i)
	}
	wg.Wait()
	for i := range ir.Members {
		if errs[i] != nil {
			return errs[i]
		}
		ir.Members[i].Spec = specs[i]
	}
	return nil
}

func resolveComposeSpecPath(specPath, composeDir, repoRoot string) string {
	if filepath.IsAbs(specPath) {
		return specPath
	}
	candidates := []string{filepath.Join(composeDir, specPath)}
	if repoRoot != "" {
		candidates = append(candidates, filepath.Join(repoRoot, specPath))
	}
	candidates = append(candidates, specPath)
	for _, candidate := range candidates {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return specPath
}

func findComposeRepoRoot(start string) string {
	dir, err := filepath.Abs(start)
	if err != nil {
		return ""
	}
	for {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

type requiredComposeChannel struct {
	label     string
	boundary  string
	fromActor string
	toActor   string
	method    string
}

var eryaClusterRequiredChannels = []requiredComposeChannel{
	{
		label:     "direct Space-to-journal",
		boundary:  boundarySpaceToJournal,
		fromActor: "SpaceActor",
		toActor:   "EventJournalActor",
		method:    "AppendBatch",
	},
	{
		label:     "direct Catalog-to-journal",
		boundary:  boundarySpaceToJournal,
		fromActor: "SpaceCatalogActor",
		toActor:   "EventJournalActor",
		method:    "AppendBatch",
	},
	{
		label:     "Space-to-catalog",
		boundary:  "SPACE_TO_CATALOG",
		fromActor: "SpaceActor",
		toActor:   "SpaceCatalogActor",
		method:    "SyncFootprint",
	},
}

func validateComposeContractRequirements(ir *ComposeIR) error {
	if ir.Name != "EryaCluster" {
		return nil
	}
	for _, req := range eryaClusterRequiredChannels {
		if composeHasRequiredChannel(ir, req) {
			continue
		}
		return specDiag(ir.File, 1, 1, "SPEC007",
			"EryaCluster compose requires %s channel (%s -> %s boundary=%s method=%s)",
			req.label, req.fromActor, req.toActor, req.boundary, req.method)
	}
	return nil
}

func composeHasRequiredChannel(ir *ComposeIR, req requiredComposeChannel) bool {
	for i := range ir.Channels {
		ch := &ir.Channels[i]
		if ch.Boundary != req.boundary || ch.Method != req.method {
			continue
		}
		if composeMemberActorType(ir, ch.From) != req.fromActor {
			continue
		}
		if composeMemberActorType(ir, ch.To) != req.toActor {
			continue
		}
		return true
	}
	return false
}

func composeMemberActorType(ir *ComposeIR, memberName string) string {
	for i := range ir.Members {
		member := &ir.Members[i]
		if member.Name != memberName {
			continue
		}
		if member.Spec != nil {
			return member.Spec.ActorType
		}
		return ""
	}
	return ""
}

func validateComposeChannels(ir *ComposeIR) error {
	byName := make(map[string]*ComposeActorRef, len(ir.Members))
	for i := range ir.Members {
		byName[ir.Members[i].Name] = &ir.Members[i]
	}
	for i := range ir.Channels {
		ch := &ir.Channels[i]
		if err := validateComposeChannel(ir.File, ch, byName); err != nil {
			return err
		}
	}
	return nil
}

func validateComposeChannel(file string, ch *ComposeChannel, members map[string]*ComposeActorRef) error {
	from, ok := members[ch.From]
	if !ok {
		return specDiag(file, ch.Line, 1, "SPEC007", "channel %q references unknown from member %q", ch.Name, ch.From)
	}
	to, ok := members[ch.To]
	if !ok {
		return specDiag(file, ch.Line, 1, "SPEC007", "channel %q references unknown to member %q", ch.Name, ch.To)
	}
	if from.Spec == nil || to.Spec == nil {
		return specDiag(file, ch.Line, 1, "SPEC007", "channel %q has unresolved member spec", ch.Name)
	}
	emits := false
	_ = walkActionStmts(from.Spec, func(st *StmtIR) error {
		if st.Kind == StmtEmit && st.EmitBoundary == ch.Boundary &&
			st.EmitActor == to.Spec.ActorType && st.EmitMethod == ch.Method {
			emits = true
		}
		return nil
	})
	if !emits {
		return specDiag(file, ch.Line, 1, "SPEC007",
			"channel %q: from member %q (%s) does not emit boundary=%q targetActor=%q method=%q",
			ch.Name, from.Name, from.Spec.ActorType, ch.Boundary, to.Spec.ActorType, ch.Method)
	}
	hasAction := false
	hasQuery := false
	for _, action := range to.Spec.Actions {
		if action.Name != ch.Method {
			continue
		}
		if action.Query {
			hasQuery = true
			continue
		}
		hasAction = true
		break
	}
	if !hasAction {
		reason := "has no rpc method"
		if hasQuery {
			reason = "declares read-only query method"
		}
		return specDiag(file, ch.Line, 1, "SPEC007",
			"channel %q: to member %q (%s) %s %q", ch.Name, to.Name, to.Spec.ActorType, reason, ch.Method)
	}
	return nil
}
