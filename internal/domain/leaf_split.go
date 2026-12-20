package domain

import (
	"fmt"
	"slices"

	"github.com/lonegunmanb/erya/internal/protocol"
)

type LeafSplitPlan struct {
	TargetSpacePaths []string          `json:"target_space_paths"`
	RouteBySourceID  map[string]string `json:"route_by_source_id"`
	DefaultTarget    string            `json:"default_target,omitempty"`
}

type LeafSplitResult struct {
	TargetStates      map[string]SpaceState `json:"target_states"`
	SharedAncestor    SpaceState            `json:"shared_ancestor"`
	HoistedAnchors    []string              `json:"hoisted_anchors,omitempty"`
	MovedTombstoneIDs []string              `json:"moved_tombstone_ids,omitempty"`
	PrunedWeakLinkIDs []string              `json:"pruned_weak_link_ids,omitempty"`
}

type normalizedLeafPlan struct {
	targets       []string
	targetSet     map[string]bool
	routes        map[string]string
	defaultTarget string
}

type leafSplitContext struct {
	plan               normalizedLeafPlan
	src                SpaceState
	targets            map[string]SpaceState
	sharedAncestor     SpaceState
	ancestorOntologies []OntologyLayer
	admin              protocol.CallerPrincipal
	obsDest            map[string]string
	mentionDest        map[string]string
	claimDest          map[string]string
	linkDest           map[string]string
	destObs            map[string]map[string]bool
	maxSeq             map[string]uint64
	hoistedAnchors     []string
	prunedWeakLinks    []string
	movedTombstones    []string
}

func SplitLeafSpace(
	cat CatalogState,
	ancestorOntologies []OntologyLayer,
	src SpaceState,
	targets map[string]SpaceState,
	sharedAncestor SpaceState,
	admin protocol.CallerPrincipal,
	plan LeafSplitPlan,
) (LeafSplitResult, error) {
	if !admin.IsHumanGovernanceAuthorized() {
		return LeafSplitResult{}, ErrGovernanceHumanOnly
	}
	normTargets, err := normalizeLeafTargets(cat, targets)
	if err != nil {
		return LeafSplitResult{}, err
	}
	normPlan, err := normalizeLeafPlan(plan, normTargets)
	if err != nil {
		return LeafSplitResult{}, err
	}
	shared, err := normalizeSharedAncestor(cat, sharedAncestor, normPlan)
	if err != nil {
		return LeafSplitResult{}, err
	}
	ctx := newLeafSplitContext(ancestorOntologies, src, normTargets, shared, normPlan, admin)
	if err := routeObservationsAndClaims(ctx); err != nil {
		return LeafSplitResult{}, err
	}
	if err := partitionLinksAndHoistShared(ctx); err != nil {
		return LeafSplitResult{}, err
	}
	if err := validateEvidenceDependencies(ctx); err != nil {
		return LeafSplitResult{}, err
	}
	if err := migrateTombstonesAndAdvanceSeq(ctx); err != nil {
		return LeafSplitResult{}, err
	}
	refreshLeafSplitAdjacency(ctx)
	return buildLeafSplitResult(ctx), nil
}

func refreshLeafSplitAdjacency(ctx *leafSplitContext) {
	sharedLayers := make([]OntologyLayer, 0, len(ctx.ancestorOntologies))
	sharedLayers = append(sharedLayers, ctx.ancestorOntologies...)
	ctx.sharedAncestor.Adjacency = RebuildSpaceAdjacency(
		ResolveEffectiveOntology(sharedLayers, ctx.sharedAncestor.Ontology, nil, ""), ctx.sharedAncestor,
	)
	for _, targetPath := range ctx.plan.targets {
		target := ctx.targets[targetPath]
		// Targets can be nested below intermediate branches whose ontology is not
		// part of this call; invalidate so preview rebuilds with the full chain.
		target.Adjacency = AdjacencyIndex{}
		ctx.targets[targetPath] = target
	}
}

func normalizeLeafTargets(
	cat CatalogState,
	targets map[string]SpaceState,
) (map[string]SpaceState, error) {
	out := make(map[string]SpaceState, len(targets))
	for raw, state := range targets {
		norm, err := NormalizeSpacePath(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: target %q: %w", ErrInvalidSplitPlan, raw, err)
		}
		if _, exists := out[norm]; exists {
			return nil, fmt.Errorf("%w: duplicate target %q", ErrInvalidSplitPlan, norm)
		}
		if err := validateLeafTargetCatalog(cat, norm, state); err != nil {
			return nil, err
		}
		out[norm] = state.Clone()
	}
	return out, nil
}

func validateLeafTargetCatalog(cat CatalogState, path string, state SpaceState) error {
	if _, ok := cat.Spaces[path]; !ok {
		return fmt.Errorf("%w: target %q is not in catalog", ErrInvalidSplitPlan, path)
	}
	for other := range cat.Spaces {
		if IsStrictAncestor(path, other) {
			return fmt.Errorf("%w: target %q is not a leaf", ErrInvalidSplitPlan, path)
		}
	}
	statePath, err := NormalizeSpacePath(state.SpacePath)
	if err != nil || statePath != path {
		return fmt.Errorf("%w: target %q state path %q mismatch", ErrInvalidSplitPlan, path, state.SpacePath)
	}
	return nil
}

func normalizeLeafPlan(
	plan LeafSplitPlan,
	targets map[string]SpaceState,
) (normalizedLeafPlan, error) {
	out := normalizedLeafPlan{
		targets:   make([]string, 0, len(plan.TargetSpacePaths)),
		targetSet: make(map[string]bool),
		routes:    make(map[string]string),
	}
	if len(plan.TargetSpacePaths) < 2 {
		return out, fmt.Errorf("%w: at least two target spaces required", ErrInvalidSplitPlan)
	}
	for _, raw := range plan.TargetSpacePaths {
		norm, err := NormalizeSpacePath(raw)
		if err != nil {
			return out, fmt.Errorf("%w: target %q: %w", ErrInvalidSplitPlan, raw, err)
		}
		if out.targetSet[norm] {
			return out, fmt.Errorf("%w: duplicate target %q", ErrInvalidSplitPlan, norm)
		}
		if _, ok := targets[norm]; !ok {
			return out, fmt.Errorf("%w: target state %q missing", ErrInvalidSplitPlan, norm)
		}
		out.targetSet[norm] = true
		out.targets = append(out.targets, norm)
	}
	slices.Sort(out.targets)
	for sourceID, raw := range plan.RouteBySourceID {
		if evidenceIsBlank(sourceID) {
			return out, fmt.Errorf("%w: blank source id", ErrInvalidSplitPlan)
		}
		norm, err := NormalizeSpacePath(raw)
		if err != nil || !out.targetSet[norm] {
			return out, fmt.Errorf("%w: route %q -> %q is not a target", ErrInvalidSplitPlan, sourceID, raw)
		}
		out.routes[sourceID] = norm
	}
	if !evidenceIsBlank(plan.DefaultTarget) {
		norm, err := NormalizeSpacePath(plan.DefaultTarget)
		if err != nil || !out.targetSet[norm] {
			return out, fmt.Errorf("%w: default target %q is not a target", ErrInvalidSplitPlan, plan.DefaultTarget)
		}
		out.defaultTarget = norm
	}
	return out, nil
}

func normalizeSharedAncestor(
	cat CatalogState,
	shared SpaceState,
	plan normalizedLeafPlan,
) (SpaceState, error) {
	norm, err := NormalizeSpacePath(shared.SpacePath)
	if err != nil {
		return shared, fmt.Errorf("%w: shared ancestor: %w", ErrInvalidSplitPlan, err)
	}
	if _, ok := cat.Spaces[norm]; !ok {
		return shared, fmt.Errorf("%w: shared ancestor %q is not in catalog", ErrInvalidSplitPlan, norm)
	}
	lca, err := LowestCommonAncestor(plan.targets)
	if err != nil || lca != norm {
		return shared, fmt.Errorf("%w: shared ancestor %q is not nearest common ancestor", ErrInvalidSplitPlan, norm)
	}
	for _, target := range plan.targets {
		if !IsStrictAncestor(norm, target) {
			return shared, fmt.Errorf("%w: shared ancestor %q must strictly cover target %q", ErrInvalidSplitPlan, norm, target)
		}
	}
	shared = shared.Clone()
	shared.SpacePath = norm
	return shared, nil
}

func newLeafSplitContext(
	ancestorOntologies []OntologyLayer,
	src SpaceState,
	targets map[string]SpaceState,
	shared SpaceState,
	plan normalizedLeafPlan,
	admin protocol.CallerPrincipal,
) *leafSplitContext {
	ctx := &leafSplitContext{
		plan: plan, src: src, targets: targets, sharedAncestor: shared,
		ancestorOntologies: ancestorOntologies, admin: admin,
		obsDest: make(map[string]string), mentionDest: make(map[string]string),
		claimDest: make(map[string]string), linkDest: make(map[string]string),
		destObs: make(map[string]map[string]bool),
		maxSeq:  make(map[string]uint64),
	}
	for path := range targets {
		ctx.destObs[path] = make(map[string]bool)
	}
	return ctx
}

func routeObservationsAndClaims(ctx *leafSplitContext) error {
	if err := routeObservations(ctx); err != nil {
		return err
	}
	if err := routeMentions(ctx); err != nil {
		return err
	}
	return routeClaims(ctx)
}

func routeObservations(ctx *leafSplitContext) error {
	ids := sortedObservationIDs(ctx.src.Ledger)
	for _, id := range ids {
		obs := ctx.src.Ledger.Observations[id]
		dest, err := routeObservationDest(ctx.plan, obs.SourceID)
		if err != nil {
			return err
		}
		obs.CitesObsIDs = cloneLedgerStringSlice(obs.CitesObsIDs)
		obs.SpacePath = dest
		target := ctx.targets[dest]
		if err := putRoutedObservation(&target, obs); err != nil {
			return err
		}
		ctx.targets[dest] = target
		ctx.obsDest[id] = dest
		ctx.destObs[dest][id] = true
		noteLeafSeq(ctx, dest, obs.Seq)
	}
	return nil
}

func validateEvidenceDependencies(ctx *leafSplitContext) error {
	for _, dest := range ctx.plan.targets {
		if err := validateDestinationObservationRefs(ctx, dest); err != nil {
			return err
		}
		if err := validateDestinationLinkRefs(ctx, dest); err != nil {
			return err
		}
	}
	return nil
}

func validateDestinationObservationRefs(ctx *leafSplitContext, dest string) error {
	ids := sortedDestSet(ctx.destObs[dest])
	for _, obsID := range ids {
		obs := ctx.targets[dest].Ledger.Observations[obsID]
		for _, citedID := range obs.CitesObsIDs {
			if citedDest, ok := ctx.obsDest[citedID]; ok {
				if citedDest != dest {
					return fmt.Errorf("%w: observation %q cites %q routed to %q",
						ErrInvalidSplitPlan, obsID, citedID, citedDest)
				}
				continue
			}
			if _, exists := ctx.targets[dest].Ledger.Observations[citedID]; exists {
				return fmt.Errorf("%w: unresolved citation %q in observation %q binds destination row",
					ErrInvalidSplitPlan, citedID, obsID)
			}
		}
	}
	return nil
}

func validateDestinationLinkRefs(ctx *leafSplitContext, dest string) error {
	for _, linkID := range sortedLinkIDs(ctx.src.Ledger) {
		if ctx.linkDest[linkID] != dest {
			continue
		}
		supportID := ctx.src.Ledger.MentionLinks[linkID].ObsID
		if supportDest, ok := ctx.obsDest[supportID]; ok {
			if supportDest != dest {
				return fmt.Errorf("%w: mention link %q support %q routed to %q",
					ErrInvalidSplitPlan, linkID, supportID, supportDest)
			}
			continue
		}
		if _, exists := ctx.targets[dest].Ledger.Observations[supportID]; exists {
			return fmt.Errorf("%w: unresolved support %q for link %q binds destination row",
				ErrInvalidSplitPlan, supportID, linkID)
		}
	}
	return nil
}

func putRoutedObservation(target *SpaceState, obs Observation) error {
	if target.Ledger.Observations == nil {
		target.Ledger.Observations = make(map[string]Observation)
	}
	if existing, ok := target.Ledger.Observations[obs.ID]; ok {
		if !evObservationPayloadEqual(existing, obs) || existing.Seq != obs.Seq {
			return fmt.Errorf("%w: observation %q", ErrConflictingID, obs.ID)
		}
		return nil
	}
	target.Ledger.Observations[obs.ID] = obs
	return nil
}

func routeObservationDest(plan normalizedLeafPlan, sourceID string) (string, error) {
	if dest, ok := plan.routes[sourceID]; ok {
		return dest, nil
	}
	if plan.defaultTarget != "" {
		return plan.defaultTarget, nil
	}
	return "", fmt.Errorf("%w: unmapped source %q", ErrInvalidSplitPlan, sourceID)
}

func routeMentions(ctx *leafSplitContext) error {
	for _, id := range sortedMentionIDs(ctx.src.Ledger) {
		mention := ctx.src.Ledger.Mentions[id]
		dest, ok := ctx.obsDest[mention.ObsID]
		if !ok {
			return fmt.Errorf("%w: mention %q has unmigrated observation", ErrInvalidSplitPlan, id)
		}
		target := ctx.targets[dest]
		if err := putRoutedMention(&target, mention); err != nil {
			return err
		}
		ctx.targets[dest] = target
		ctx.mentionDest[id] = dest
		noteLeafSeq(ctx, dest, mention.Seq)
	}
	return nil
}

func putRoutedMention(target *SpaceState, mention ScopedMention) error {
	if target.Ledger.Mentions == nil {
		target.Ledger.Mentions = make(map[string]ScopedMention)
	}
	if existing, ok := target.Ledger.Mentions[mention.ID]; ok {
		if !evMentionPayloadEqual(existing, mention) || existing.Seq != mention.Seq {
			return fmt.Errorf("%w: mention %q", ErrConflictingID, mention.ID)
		}
		return nil
	}
	target.Ledger.Mentions[mention.ID] = mention
	return nil
}

func routeClaims(ctx *leafSplitContext) error {
	for _, id := range sortedClaimIDs(ctx.src.Ledger) {
		claim := ctx.src.Ledger.Claims[id]
		dest, ok := ctx.obsDest[claim.ObsID]
		if !ok {
			return fmt.Errorf("%w: claim %q has unmigrated observation", ErrInvalidSplitPlan, id)
		}
		claim.ArgMentionIDs = cloneLedgerStringSlice(claim.ArgMentionIDs)
		claim.ScalarArgIndexes = slices.Clone(claim.ScalarArgIndexes)
		target := ctx.targets[dest]
		if err := putRoutedClaim(&target, claim); err != nil {
			return err
		}
		ctx.targets[dest] = target
		ctx.claimDest[id] = dest
		noteLeafSeq(ctx, dest, claim.Seq)
	}
	return nil
}

func putRoutedClaim(target *SpaceState, claim Claim) error {
	if target.Ledger.Claims == nil {
		target.Ledger.Claims = make(map[string]Claim)
	}
	if existing, ok := target.Ledger.Claims[claim.ID]; ok {
		if !evClaimPayloadEqual(existing, claim) || existing.Seq != claim.Seq {
			return fmt.Errorf("%w: claim %q", ErrConflictingID, claim.ID)
		}
		return nil
	}
	target.Ledger.Claims[claim.ID] = claim
	return nil
}

func partitionLinksAndHoistShared(ctx *leafSplitContext) error {
	if err := partitionMentionLinks(ctx); err != nil {
		return err
	}
	if err := hoistSharedSameAsClusters(ctx); err != nil {
		return err
	}
	return refreshTargetBaselines(ctx)
}

func partitionMentionLinks(ctx *leafSplitContext) error {
	for _, id := range sortedLinkIDs(ctx.src.Ledger) {
		link := ctx.src.Ledger.MentionLinks[id]
		left, okLeft := ctx.mentionDest[link.LeftMentionID]
		right, okRight := ctx.mentionDest[link.RightMentionID]
		if !okLeft || !okRight {
			continue
		}
		if left == right {
			target := ctx.targets[left]
			if err := putRoutedLink(&target, link); err != nil {
				return err
			}
			ctx.targets[left] = target
			ctx.linkDest[id] = left
			noteLeafSeq(ctx, left, link.Seq)
			continue
		}
		if link.Kind == MentionPossiblySame {
			ctx.prunedWeakLinks = append(ctx.prunedWeakLinks, id)
		}
	}
	return nil
}

func putRoutedLink(target *SpaceState, link MentionLink) error {
	if target.Ledger.MentionLinks == nil {
		target.Ledger.MentionLinks = make(map[string]MentionLink)
	}
	if existing, ok := target.Ledger.MentionLinks[link.ID]; ok {
		if !evMentionLinkPayloadEqual(existing, link) || existing.Seq != link.Seq {
			return fmt.Errorf("%w: mention link %q", ErrConflictingID, link.ID)
		}
		return nil
	}
	target.Ledger.MentionLinks[link.ID] = link
	return nil
}

func hoistSharedSameAsClusters(ctx *leafSplitContext) error {
	mentions := ResolveCanonicalMentions(ctx.src.Ledger, 0)
	keys := sortedClusterKeys(mentions.ClusterMembers)
	for _, canonical := range keys {
		members := mentions.ClusterMembers[canonical]
		if !clusterSpansTargets(ctx, members) {
			continue
		}
		if err := hoistSharedCluster(ctx, canonical, members); err != nil {
			return err
		}
	}
	ctx.hoistedAnchors = sortedUniqueStrings(ctx.hoistedAnchors)
	return nil
}

func clusterSpansTargets(ctx *leafSplitContext, members []string) bool {
	first := ""
	for _, member := range members {
		dest, ok := ctx.mentionDest[member]
		if !ok {
			continue
		}
		if first == "" {
			first = dest
			continue
		}
		if dest != first {
			return true
		}
	}
	return false
}

func hoistSharedCluster(ctx *leafSplitContext, canonical string, members []string) error {
	anchor := "anchor:split:" + canonical
	entityKind, surface, err := sharedClusterIdentity(ctx.src.Ledger, canonical, members)
	if err != nil {
		return err
	}
	obsID := "split-obs:" + canonical
	seq := nextSharedSeq(&ctx.sharedAncestor)
	obs := Observation{
		ID: obsID, SpacePath: ctx.sharedAncestor.SpacePath, SourceID: "split",
		SourceKind: SourceDirectRecord, Excerpt: "split shared entity " + canonical,
		Seq: seq, Author: ctx.admin,
	}
	if err := putRoutedObservation(&ctx.sharedAncestor, obs); err != nil {
		return err
	}
	mention := ScopedMention{
		ID: anchor, ObsID: obsID, EntityKind: entityKind, SurfaceText: surface,
		HoistedAnchor: anchor, Seq: seq,
	}
	if err := putRoutedMention(&ctx.sharedAncestor, mention); err != nil {
		return err
	}
	ctx.hoistedAnchors = append(ctx.hoistedAnchors, anchor)
	for _, member := range members {
		dest, ok := ctx.mentionDest[member]
		if !ok {
			continue
		}
		target := ctx.targets[dest]
		mention, ok := target.Ledger.Mentions[member]
		if !ok {
			continue
		}
		mention.HoistedAnchor = anchor
		target.Ledger.Mentions[member] = mention
		ctx.targets[dest] = target
	}
	return nil
}

func sharedClusterIdentity(
	ledger SpaceLedger,
	canonical string,
	members []string,
) (string, string, error) {
	ordered := slices.Clone(members)
	slices.Sort(ordered)
	if canonical != "" && !slices.Contains(ordered, canonical) {
		ordered = append([]string{canonical}, ordered...)
	} else if canonical != "" {
		ordered = append([]string{canonical}, ordered...)
	}
	seen := make(map[string]bool)
	for _, member := range ordered {
		if seen[member] {
			continue
		}
		seen[member] = true
		mention, ok := ledger.Mentions[member]
		if !ok {
			continue
		}
		surface := mention.SurfaceText
		if evidenceIsBlank(surface) {
			surface = member
		}
		return mention.EntityKind, surface, nil
	}
	return "", "", fmt.Errorf("%w: shared SAME_AS cluster %q has no mention", ErrInvalidSplitPlan, canonical)
}

func nextSharedSeq(shared *SpaceState) uint64 {
	seq := shared.NextSeq
	if seq == 0 {
		seq = 1
	}
	existingMax := maxLedgerSeq(shared.Ledger)
	if existingMax+1 > seq {
		seq = existingMax + 1
	}
	shared.NextSeq = seq + 1
	return seq
}

func refreshTargetBaselines(ctx *leafSplitContext) error {
	facts, err := BuildChildBaselineSnapshot(ctx.ancestorOntologies, ctx.sharedAncestor)
	if err != nil {
		return err
	}
	for _, targetPath := range ctx.plan.targets {
		target := ctx.targets[targetPath]
		target.InheritedBaseline = mergeChildBaseline(
			ctx.sharedAncestor.SpacePath, targetPath, facts, target.InheritedBaseline,
		)
		ctx.targets[targetPath] = target
	}
	return nil
}

func migrateTombstonesAndAdvanceSeq(ctx *leafSplitContext) error {
	dests := tombstoneDestinations(ctx)
	for _, id := range sortedTombstoneIDs(ctx.src.Ledger) {
		tombstone := ctx.src.Ledger.Tombstones[id]
		for _, dest := range dests[id] {
			target := ctx.targets[dest]
			if err := putRoutedTombstone(&target, tombstone); err != nil {
				return err
			}
			ctx.targets[dest] = target
			ctx.movedTombstones = append(ctx.movedTombstones, id)
			noteLeafSeq(ctx, dest, tombstone.Seq)
		}
	}
	for _, targetPath := range ctx.plan.targets {
		advanceTargetSeq(ctx, targetPath)
	}
	ctx.movedTombstones = sortedUniqueStrings(ctx.movedTombstones)
	ctx.prunedWeakLinks = sortedUniqueStrings(ctx.prunedWeakLinks)
	return nil
}

func putRoutedTombstone(target *SpaceState, tombstone Tombstone) error {
	if target.Ledger.Tombstones == nil {
		target.Ledger.Tombstones = make(map[string]Tombstone)
	}
	if existing, ok := target.Ledger.Tombstones[tombstone.ID]; ok {
		if !evTombstonePayloadEqual(existing, tombstone) || existing.Seq != tombstone.Seq {
			return fmt.Errorf("%w: tombstone %q", ErrConflictingID, tombstone.ID)
		}
		return nil
	}
	target.Ledger.Tombstones[tombstone.ID] = tombstone
	return nil
}

func tombstoneDestinations(ctx *leafSplitContext) map[string][]string {
	dests := make(map[string]map[string]bool)
	for _, id := range sortedTombstoneIDs(ctx.src.Ledger) {
		tombstone := ctx.src.Ledger.Tombstones[id]
		switch tombstone.TargetKind {
		case TargetObservation:
			for _, dest := range ctx.plan.targets {
				if ctx.destObs[dest][tombstone.TargetID] {
					addTombstoneDest(dests, id, dest)
				}
			}
		case TargetClaim:
			if dest, ok := ctx.claimDest[tombstone.TargetID]; ok {
				addTombstoneDest(dests, id, dest)
			}
		case TargetMentionLink:
			if dest, ok := ctx.linkDest[tombstone.TargetID]; ok {
				addTombstoneDest(dests, id, dest)
			}
		case TargetTombstone:
		}
	}
	resolveTombstoneOfTombstone(ctx.src.Ledger, dests)
	return sortedTombstoneDestinations(dests)
}

func addTombstoneDest(dests map[string]map[string]bool, tombstoneID, dest string) bool {
	if dests[tombstoneID] == nil {
		dests[tombstoneID] = make(map[string]bool)
	}
	if dests[tombstoneID][dest] {
		return false
	}
	dests[tombstoneID][dest] = true
	return true
}

func resolveTombstoneOfTombstone(ledger SpaceLedger, dests map[string]map[string]bool) {
	ids := sortedTombstoneIDs(ledger)
	for {
		changed := false
		for _, id := range ids {
			tombstone := ledger.Tombstones[id]
			if tombstone.TargetKind != TargetTombstone {
				continue
			}
			targetDests := sortedDestSet(dests[tombstone.TargetID])
			for _, dest := range targetDests {
				if addTombstoneDest(dests, id, dest) {
					changed = true
				}
			}
		}
		if !changed {
			return
		}
	}
}

func sortedDestSet(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for dest := range set {
		out = append(out, dest)
	}
	slices.Sort(out)
	return out
}

func sortedTombstoneDestinations(dests map[string]map[string]bool) map[string][]string {
	out := make(map[string][]string, len(dests))
	for id, set := range dests {
		if len(set) == 0 {
			continue
		}
		out[id] = sortedDestSet(set)
	}
	return out
}

func advanceTargetSeq(ctx *leafSplitContext, targetPath string) {
	target := ctx.targets[targetPath]
	next := target.NextSeq
	if next == 0 {
		next = 1
	}
	existingMax := maxLedgerSeq(target.Ledger)
	if existingMax+1 > next {
		next = existingMax + 1
	}
	if maxSeq, ok := ctx.maxSeq[targetPath]; ok && maxSeq+1 > next {
		next = maxSeq + 1
	}
	target.NextSeq = next
	ctx.targets[targetPath] = target
}

func maxLedgerSeq(ledger SpaceLedger) uint64 {
	var maxSeq uint64
	for _, obs := range ledger.Observations {
		if obs.Seq > maxSeq {
			maxSeq = obs.Seq
		}
	}
	for _, mention := range ledger.Mentions {
		if mention.Seq > maxSeq {
			maxSeq = mention.Seq
		}
	}
	for _, claim := range ledger.Claims {
		if claim.Seq > maxSeq {
			maxSeq = claim.Seq
		}
	}
	for _, link := range ledger.MentionLinks {
		if link.Seq > maxSeq {
			maxSeq = link.Seq
		}
	}
	for _, tombstone := range ledger.Tombstones {
		if tombstone.Seq > maxSeq {
			maxSeq = tombstone.Seq
		}
	}
	return maxSeq
}

func buildLeafSplitResult(ctx *leafSplitContext) LeafSplitResult {
	return LeafSplitResult{
		TargetStates:      ctx.targets,
		SharedAncestor:    ctx.sharedAncestor,
		HoistedAnchors:    slices.Clone(ctx.hoistedAnchors),
		MovedTombstoneIDs: slices.Clone(ctx.movedTombstones),
		PrunedWeakLinkIDs: slices.Clone(ctx.prunedWeakLinks),
	}
}

func noteLeafSeq(ctx *leafSplitContext, dest string, seq uint64) {
	if seq > ctx.maxSeq[dest] {
		ctx.maxSeq[dest] = seq
	}
}

func sortedObservationIDs(ledger SpaceLedger) []string {
	ids := make([]string, 0, len(ledger.Observations))
	for id := range ledger.Observations {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func sortedMentionIDs(ledger SpaceLedger) []string {
	ids := make([]string, 0, len(ledger.Mentions))
	for id := range ledger.Mentions {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func sortedLinkIDs(ledger SpaceLedger) []string {
	ids := make([]string, 0, len(ledger.MentionLinks))
	for id := range ledger.MentionLinks {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func sortedTombstoneIDs(ledger SpaceLedger) []string {
	ids := make([]string, 0, len(ledger.Tombstones))
	for id := range ledger.Tombstones {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func sortedClusterKeys(clusters map[string][]string) []string {
	keys := make([]string, 0, len(clusters))
	for key := range clusters {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func sortedUniqueStrings(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}
