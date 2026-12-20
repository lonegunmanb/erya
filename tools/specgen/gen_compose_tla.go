package specgen

import (
	"fmt"
	"regexp"
	"strings"
)

var composeModuleNameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)
var composeIdentRE = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

const (
	boundarySpaceToJournal = "SPACE_TO_JOURNAL"
	boundarySymlinkProj    = "SYMLINK_PROJECTION"
)

type composeChannelPlan struct {
	Channel    ComposeChannel
	ID         string
	Obligated  string
	Outbox     string
	Acked      string
	Delivered  string
	Journal    bool
	Projection bool
}

type composeModel struct {
	Module    string
	Max       int
	Channels  []composeChannelPlan
	Vars      []string
	Journal   []string
	MaxJrnCur int
}

// GenerateComposeTLA renders the bounded joint EryaCluster TLA+ model and cfg.
func GenerateComposeTLA(c *ComposeIR) (tlaBytes, cfgBytes []byte, err error) {
	model, err := buildComposeModel(c)
	if err != nil {
		return nil, nil, err
	}
	var tla strings.Builder
	renderComposeHeader(&tla, model)
	renderComposeInit(&tla, model)
	renderCommitAction(&tla, model)
	for _, ch := range model.Channels {
		renderComposeChannelActions(&tla, model, ch)
	}
	renderComposeNext(&tla, model)
	renderComposeProperties(&tla, model)
	return []byte(tla.String()), []byte(renderComposeCFG(model)), nil
}

func buildComposeModel(c *ComposeIR) (*composeModel, error) {
	if c == nil {
		return nil, fmt.Errorf("specgen: nil ComposeIR")
	}
	if !composeModuleNameRE.MatchString(c.Name) {
		return nil, fmt.Errorf("specgen: invalid compose module name %q", c.Name)
	}
	if c.MaxInFlight <= 0 {
		return nil, fmt.Errorf("specgen: compose %s max_in_flight must be positive", c.Name)
	}
	if len(c.Channels) == 0 {
		return nil, fmt.Errorf("specgen: compose %s has no channels", c.Name)
	}
	if err := validateComposeContractRequirements(c); err != nil {
		return nil, err
	}
	model := &composeModel{Module: c.Name, Max: c.MaxInFlight}
	seen := map[string]bool{}
	for _, ch := range c.Channels {
		if !composeIdentRE.MatchString(ch.Name) {
			return nil, fmt.Errorf("specgen: compose %s invalid channel name %q", c.Name, ch.Name)
		}
		if ch.Boundary == "" || ch.Method == "" || ch.From == "" || ch.To == "" {
			return nil, fmt.Errorf("specgen: compose %s channel %q is incomplete", c.Name, ch.Name)
		}
		id := composeChannelID(ch.Name)
		if id == "" || seen[id] {
			return nil, fmt.Errorf("specgen: compose %s channel %q has empty or colliding normalized id %q", c.Name, ch.Name, id)
		}
		seen[id] = true
		plan := composeChannelPlan{
			Channel:    ch,
			ID:         id,
			Obligated:  "obligated_" + id,
			Outbox:     "outbox_" + id,
			Acked:      "acked_" + id,
			Delivered:  "delivered_" + id,
			Journal:    ch.Boundary == boundarySpaceToJournal,
			Projection: ch.Boundary == boundarySymlinkProj,
		}
		model.Channels = append(model.Channels, plan)
		model.Vars = append(model.Vars, plan.Obligated, plan.Outbox, plan.Acked, plan.Delivered)
		if plan.Journal {
			model.Journal = append(model.Journal, plan.Acked)
		}
	}
	model.Vars = append([]string{"space_revision"}, model.Vars...)
	model.Vars = append(model.Vars, "journal_cursor", "via_epoch")
	model.MaxJrnCur = model.Max * len(model.Journal)
	return model, nil
}

func composeChannelID(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'A' && r <= 'Z':
			if b.Len() > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(r - 'A' + 'a')
		case r == '_' || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		default:
			return ""
		}
	}
	return "ch_" + strings.Trim(b.String(), "_")
}

func renderComposeHeader(b *strings.Builder, m *composeModel) {
	fmt.Fprintf(b, "---- MODULE %s ----\n", m.Module)
	b.WriteString("EXTENDS Naturals, TLC\n\n")
	fmt.Fprintf(b, "MaxInFlight == %d\n", m.Max)
	fmt.Fprintf(b, "MaxJournalCursor == %d\n\n", m.MaxJrnCur)
	fmt.Fprintf(b, "VARIABLES %s\n", strings.Join(m.Vars, ", "))
	fmt.Fprintf(b, "vars == <<%s>>\n", strings.Join(m.Vars, ", "))
	terms := make([]string, 0, len(m.Channels))
	for _, ch := range m.Channels {
		terms = append(terms, ch.Outbox)
	}
	fmt.Fprintf(b, "TotalOutstanding == %s\n", strings.Join(terms, " + "))
}

func renderComposeInit(b *strings.Builder, m *composeModel) {
	b.WriteString("\nInit ==\n")
	b.WriteString("    /\\ space_revision = 0\n")
	for _, ch := range m.Channels {
		fmt.Fprintf(b, "    /\\ %s = 0\n", ch.Obligated)
		fmt.Fprintf(b, "    /\\ %s = 0\n", ch.Outbox)
		fmt.Fprintf(b, "    /\\ %s = 0\n", ch.Acked)
		fmt.Fprintf(b, "    /\\ %s = 0\n", ch.Delivered)
	}
	b.WriteString("    /\\ journal_cursor = 0\n")
	b.WriteString("    /\\ via_epoch = 0\n")
}

func renderCommitAction(b *strings.Builder, m *composeModel) {
	b.WriteString("\nCommitSpaceRevision ==\n")
	b.WriteString("    /\\ space_revision = 0\n")
	b.WriteString("    /\\ space_revision' = 1\n")
	changed := []string{"space_revision"}
	for _, ch := range m.Channels {
		fmt.Fprintf(b, "    /\\ %s' = 1\n", ch.Obligated)
		changed = append(changed, ch.Obligated)
	}
	writeComposeUnchanged(b, m, changed...)
}

func renderComposeChannelActions(b *strings.Builder, m *composeModel, ch composeChannelPlan) {
	renderEnqueueAction(b, m, ch)
	renderDeliverAction(b, m, ch)
	renderAckAction(b, m, ch)
	renderDuplicateDeliverAction(b, m, ch)
	renderTransientRetryAction(b, m, ch)
}

func renderEnqueueAction(b *strings.Builder, m *composeModel, ch composeChannelPlan) {
	fmt.Fprintf(b, "\nEnqueue_%s ==\n", ch.ID)
	fmt.Fprintf(b, "    /\\ %s > 0\n", ch.Obligated)
	b.WriteString("    /\\ TotalOutstanding < MaxInFlight\n")
	fmt.Fprintf(b, "    /\\ %s' = (%s - 1)\n", ch.Obligated, ch.Obligated)
	fmt.Fprintf(b, "    /\\ %s' = (%s + 1)\n", ch.Outbox, ch.Outbox)
	writeComposeUnchanged(b, m, ch.Obligated, ch.Outbox)
}

func renderDeliverAction(b *strings.Builder, m *composeModel, ch composeChannelPlan) {
	fmt.Fprintf(b, "\nDeliver_%s ==\n", ch.ID)
	fmt.Fprintf(b, "    /\\ %s < (%s + %s)\n", ch.Delivered, ch.Acked, ch.Outbox)
	fmt.Fprintf(b, "    /\\ %s' = (%s + 1)\n", ch.Delivered, ch.Delivered)
	changed := []string{ch.Delivered}
	if ch.Journal {
		b.WriteString("    /\\ journal_cursor' = (journal_cursor + 1)\n")
		changed = append(changed, "journal_cursor")
	}
	if ch.Projection {
		b.WriteString("    /\\ via_epoch' = (IF via_epoch < MaxInFlight THEN (via_epoch + 1) ELSE via_epoch)\n")
		changed = append(changed, "via_epoch")
	}
	writeComposeUnchanged(b, m, changed...)
}

func renderAckAction(b *strings.Builder, m *composeModel, ch composeChannelPlan) {
	fmt.Fprintf(b, "\nAck_%s ==\n", ch.ID)
	fmt.Fprintf(b, "    /\\ %s < %s\n", ch.Acked, ch.Delivered)
	fmt.Fprintf(b, "    /\\ %s' = (%s - 1)\n", ch.Outbox, ch.Outbox)
	fmt.Fprintf(b, "    /\\ %s' = (%s + 1)\n", ch.Acked, ch.Acked)
	writeComposeUnchanged(b, m, ch.Outbox, ch.Acked)
}

func renderDuplicateDeliverAction(b *strings.Builder, m *composeModel, ch composeChannelPlan) {
	fmt.Fprintf(b, "\nDuplicateDeliver_%s ==\n", ch.ID)
	fmt.Fprintf(b, "    /\\ %s > 0\n", ch.Delivered)
	fmt.Fprintf(b, "    /\\ %s > 0\n", ch.Outbox)
	b.WriteString("    /\\ UNCHANGED vars\n")
}

func renderTransientRetryAction(b *strings.Builder, m *composeModel, ch composeChannelPlan) {
	fmt.Fprintf(b, "\nTransientRetry_%s ==\n", ch.ID)
	fmt.Fprintf(b, "    /\\ %s > 0\n", ch.Outbox)
	b.WriteString("    /\\ UNCHANGED vars\n")
}

func writeComposeUnchanged(b *strings.Builder, m *composeModel, changed ...string) {
	skip := make(map[string]bool, len(changed))
	for _, name := range changed {
		skip[name] = true
	}
	unchanged := make([]string, 0, len(m.Vars)-len(changed))
	for _, name := range m.Vars {
		if !skip[name] {
			unchanged = append(unchanged, name)
		}
	}
	fmt.Fprintf(b, "    /\\ UNCHANGED <<%s>>\n", strings.Join(unchanged, ", "))
}

func renderComposeNext(b *strings.Builder, m *composeModel) {
	b.WriteString("\nProgressSteps ==\n")
	b.WriteString("    \\/ CommitSpaceRevision\n")
	for _, ch := range m.Channels {
		fmt.Fprintf(b, "    \\/ Enqueue_%s\n", ch.ID)
		fmt.Fprintf(b, "    \\/ Deliver_%s\n", ch.ID)
		fmt.Fprintf(b, "    \\/ Ack_%s\n", ch.ID)
	}
	b.WriteString("\nStutterSteps ==\n")
	for _, ch := range m.Channels {
		fmt.Fprintf(b, "    \\/ DuplicateDeliver_%s\n", ch.ID)
		fmt.Fprintf(b, "    \\/ TransientRetry_%s\n", ch.ID)
	}
	b.WriteString("\nQuiescentIdle ==\n")
	b.WriteString("    /\\ ~ENABLED ProgressSteps\n")
	b.WriteString("    /\\ UNCHANGED vars\n")
	b.WriteString("\nNext ==\n")
	b.WriteString("    \\/ ProgressSteps\n")
	b.WriteString("    \\/ StutterSteps\n")
	b.WriteString("    \\/ QuiescentIdle\n")
	b.WriteString("\nSpec ==\n")
	b.WriteString("    /\\ Init\n")
	b.WriteString("    /\\ [][Next]_vars\n")
	b.WriteString("    /\\ WF_vars(ProgressSteps)\n")
	for _, ch := range m.Channels {
		fmt.Fprintf(b, "    /\\ WF_vars(Deliver_%s)\n", ch.ID)
		fmt.Fprintf(b, "    /\\ WF_vars(Ack_%s)\n", ch.ID)
	}
}

func renderComposeProperties(b *strings.Builder, m *composeModel) {
	b.WriteString("\nTypeOK ==\n")
	b.WriteString("    /\\ space_revision \\in 0..1\n")
	for _, ch := range m.Channels {
		fmt.Fprintf(b, "    /\\ %s \\in 0..1\n", ch.Obligated)
		fmt.Fprintf(b, "    /\\ %s \\in 0..MaxInFlight\n", ch.Outbox)
		fmt.Fprintf(b, "    /\\ %s \\in 0..MaxInFlight\n", ch.Acked)
		fmt.Fprintf(b, "    /\\ %s \\in 0..MaxInFlight\n", ch.Delivered)
	}
	b.WriteString("    /\\ journal_cursor \\in 0..MaxJournalCursor\n")
	b.WriteString("    /\\ via_epoch \\in 0..MaxInFlight\n")
	b.WriteString("\nInvOutstandingWithinMaxInFlight ==\n")
	b.WriteString("    /\\ TotalOutstanding <= MaxInFlight\n")
	b.WriteString("\nInvAckedNeverExceedsDelivered ==\n")
	for _, ch := range m.Channels {
		fmt.Fprintf(b, "    /\\ %s <= %s\n", ch.Acked, ch.Delivered)
	}
	sum := "0"
	if len(m.Journal) > 0 {
		sum = strings.Join(m.Journal, " + ")
	}
	fmt.Fprintf(b, "\nJournalAckedTotal ==\n    %s\n", sum)
	b.WriteString("\nInvJournalCursorMatchesAckedOutbox ==\n")
	b.WriteString("    /\\ (JournalAckedTotal <= journal_cursor)\n")
	b.WriteString("    /\\ (journal_cursor <= MaxJournalCursor)\n")
	b.WriteString("\nAllObligationsDispatched ==\n")
	for _, ch := range m.Channels {
		fmt.Fprintf(b, "    /\\ %s = 0\n", ch.Obligated)
	}
	b.WriteString("\nAllOutboxDrained ==\n")
	for _, ch := range m.Channels {
		fmt.Fprintf(b, "    /\\ %s = 0\n", ch.Outbox)
	}
	b.WriteString("\nAllAckedDelivered ==\n")
	for _, ch := range m.Channels {
		fmt.Fprintf(b, "    /\\ %s = %s\n", ch.Acked, ch.Delivered)
		fmt.Fprintf(b, "    /\\ %s > 0\n", ch.Acked)
	}
	b.WriteString("\nProjectionDelivered ==\n")
	hasProjection := false
	for _, ch := range m.Channels {
		if ch.Projection {
			hasProjection = true
			break
		}
	}
	if hasProjection {
		b.WriteString("    /\\ via_epoch > 0\n")
	} else {
		b.WriteString("    TRUE\n")
	}
	b.WriteString("\nPipelineConverged ==\n")
	b.WriteString("    /\\ AllObligationsDispatched\n")
	b.WriteString("    /\\ AllOutboxDrained\n")
	b.WriteString("    /\\ AllAckedDelivered\n")
	b.WriteString("    /\\ ProjectionDelivered\n")
	b.WriteString("\nLiveAllOutboxEventuallyDrained ==\n")
	for _, ch := range m.Channels {
		fmt.Fprintf(b, "    /\\ ((%s > 0) ~> (%s = 0))\n", ch.Outbox, ch.Outbox)
	}
	b.WriteString("\nLiveCrossActorPipelineConverges ==\n")
	b.WriteString("    /\\ (space_revision = 0) ~> ((space_revision = 1) /\\ PipelineConverged)\n")
	b.WriteString("\n====\n")
}

func renderComposeCFG(m *composeModel) string {
	var b strings.Builder
	b.WriteString("SPECIFICATION Spec\n")
	b.WriteString("INVARIANT TypeOK\n")
	b.WriteString("INVARIANT InvOutstandingWithinMaxInFlight\n")
	b.WriteString("INVARIANT InvAckedNeverExceedsDelivered\n")
	b.WriteString("INVARIANT InvJournalCursorMatchesAckedOutbox\n")
	b.WriteString("PROPERTY LiveAllOutboxEventuallyDrained\n")
	b.WriteString("PROPERTY LiveCrossActorPipelineConverges\n")
	return b.String()
}
