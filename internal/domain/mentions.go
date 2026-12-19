package domain

import (
	"cmp"
	"slices"
)

type ConflictCluster struct {
	Members         []string `json:"members"`
	ViolatedLinkIDs []string `json:"violated_link_ids"`
}

type MentionResolution struct {
	CanonicalByMention map[string]string   `json:"canonical_by_mention"`
	ClusterMembers     map[string][]string `json:"cluster_members"`
	PossiblySamePairs  [][2]string         `json:"possibly_same_pairs,omitempty"`
	Conflicts          []ConflictCluster   `json:"conflicts,omitempty"`
}

func ResolveCanonicalMentions(l SpaceLedger, asOfSeq uint64) MentionResolution {
	ids := collectMentionUniverse(l, asOfSeq)
	parent := make(map[string]string, len(ids))
	rank := make(map[string]int, len(ids))
	for id := range ids {
		parent[id] = id
	}
	linkIDs := activeMentionLinkIDs(l, asOfSeq)
	pairs := make([][2]string, 0)
	for _, id := range linkIDs {
		link := l.MentionLinks[id]
		switch link.Kind {
		case MentionSameAs:
			mentionUnion(parent, rank, link.LeftMentionID, link.RightMentionID)
		case MentionPossiblySame:
			pairs = append(pairs, mentionOrderedPair(link.LeftMentionID, link.RightMentionID))
		}
	}
	pairs = mentionSortedUniquePairs(pairs)
	components := mentionGroupComponents(parent)
	violations := mentionCollectCannotLinkViolations(l, linkIDs, parent)
	anchors := mentionCollectAnchors(l, asOfSeq)
	return mentionBuildResolution(parent, components, anchors, violations, pairs)
}

func collectMentionUniverse(l SpaceLedger, asOfSeq uint64) map[string]bool {
	ids := make(map[string]bool)
	for id, mention := range l.Mentions {
		if evidenceWithinSeq(mention.Seq, asOfSeq) && isValidScopedMentionID(id) {
			ids[id] = true
		}
	}
	for claimID, claim := range l.Claims {
		if !IsClaimActive(l, claimID, asOfSeq) {
			continue
		}
		for _, arg := range claim.ArgMentionIDs {
			if isValidScopedMentionID(arg) {
				ids[arg] = true
			}
		}
	}
	for _, linkID := range activeMentionLinkIDs(l, asOfSeq) {
		link := l.MentionLinks[linkID]
		if isValidScopedMentionID(link.LeftMentionID) {
			ids[link.LeftMentionID] = true
		}
		if isValidScopedMentionID(link.RightMentionID) {
			ids[link.RightMentionID] = true
		}
	}
	return ids
}

func activeMentionLinkIDs(l SpaceLedger, asOfSeq uint64) []string {
	ids := make([]string, 0, len(l.MentionLinks))
	for id := range l.MentionLinks {
		if IsMentionLinkActive(l, id, asOfSeq) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func mentionOrderedPair(a, b string) [2]string {
	if b < a {
		return [2]string{b, a}
	}
	return [2]string{a, b}
}

func mentionSortedUniquePairs(pairs [][2]string) [][2]string {
	slices.SortFunc(pairs, func(a, b [2]string) int {
		if c := cmp.Compare(a[0], b[0]); c != 0 {
			return c
		}
		return cmp.Compare(a[1], b[1])
	})
	return slices.Compact(pairs)
}

func mentionEnsureNode(parent map[string]string, id string) {
	if _, ok := parent[id]; !ok {
		parent[id] = id
	}
}

func mentionFindRoot(parent map[string]string, id string) string {
	root := id
	for parent[root] != root {
		root = parent[root]
	}
	for parent[id] != id {
		next := parent[id]
		parent[id] = root
		id = next
	}
	return root
}

func mentionUnion(parent map[string]string, rank map[string]int, left, right string) {
	mentionEnsureNode(parent, left)
	mentionEnsureNode(parent, right)
	leftRoot := mentionFindRoot(parent, left)
	rightRoot := mentionFindRoot(parent, right)
	if leftRoot == rightRoot {
		return
	}
	if rank[leftRoot] < rank[rightRoot] {
		leftRoot, rightRoot = rightRoot, leftRoot
	}
	parent[rightRoot] = leftRoot
	if rank[leftRoot] == rank[rightRoot] {
		rank[leftRoot]++
	}
}

func mentionGroupComponents(parent map[string]string) map[string][]string {
	components := make(map[string][]string)
	ids := make([]string, 0, len(parent))
	for id := range parent {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		root := mentionFindRoot(parent, id)
		components[root] = append(components[root], id)
	}
	return components
}

func mentionCollectCannotLinkViolations(l SpaceLedger, linkIDs []string, parent map[string]string) map[string][]string {
	violations := make(map[string][]string)
	for _, id := range linkIDs {
		link := l.MentionLinks[id]
		if link.Kind != MentionCannotLink {
			continue
		}
		if _, ok := parent[link.LeftMentionID]; !ok {
			continue
		}
		if _, ok := parent[link.RightMentionID]; !ok {
			continue
		}
		leftRoot := mentionFindRoot(parent, link.LeftMentionID)
		if leftRoot != mentionFindRoot(parent, link.RightMentionID) {
			continue
		}
		violations[leftRoot] = append(violations[leftRoot], id)
	}
	for root, ids := range violations {
		slices.Sort(ids)
		violations[root] = slices.Compact(ids)
	}
	return violations
}

func mentionCollectAnchors(l SpaceLedger, asOfSeq uint64) map[string]string {
	anchors := make(map[string]string)
	for id, mention := range l.Mentions {
		if evidenceWithinSeq(mention.Seq, asOfSeq) && !evidenceIsBlank(mention.HoistedAnchor) {
			anchors[id] = mention.HoistedAnchor
		}
	}
	return anchors
}

func mentionCompareStringSlices(a, b []string) int {
	limit := len(a)
	if len(b) < limit {
		limit = len(b)
	}
	for i := 0; i < limit; i++ {
		if c := cmp.Compare(a[i], b[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(a), len(b))
}

func mentionSortedComponents(components map[string][]string) [][]string {
	out := make([][]string, 0, len(components))
	for _, members := range components {
		slices.Sort(members)
		out = append(out, members)
	}
	slices.SortFunc(out, mentionCompareStringSlices)
	return out
}

func mentionCollectDistinctAnchors(members []string, anchors map[string]string) map[string]bool {
	distinct := make(map[string]bool)
	for _, member := range members {
		if anchor, ok := anchors[member]; ok && !evidenceIsBlank(anchor) {
			distinct[anchor] = true
		}
	}
	return distinct
}

func mentionApplyConflict(res *MentionResolution, members []string, violated []string) {
	conflictViolations := make([]string, 0, len(violated))
	conflictViolations = append(conflictViolations, violated...)
	res.Conflicts = append(res.Conflicts, ConflictCluster{
		Members:         slices.Clone(members),
		ViolatedLinkIDs: conflictViolations,
	})
	for _, member := range members {
		res.CanonicalByMention[member] = member
		res.ClusterMembers[member] = []string{member}
	}
}

func mentionApplyMergedCluster(res *MentionResolution, members []string, distinctAnchors map[string]bool) {
	canonical := members[0]
	if len(distinctAnchors) == 1 {
		for anchor := range distinctAnchors {
			canonical = anchor
		}
	}
	for _, member := range members {
		res.CanonicalByMention[member] = canonical
		res.ClusterMembers[canonical] = append(res.ClusterMembers[canonical], member)
	}
}

func mentionBuildResolution(
	parent map[string]string,
	components map[string][]string,
	anchors map[string]string,
	violations map[string][]string,
	pairs [][2]string,
) MentionResolution {
	res := MentionResolution{
		CanonicalByMention: make(map[string]string),
		ClusterMembers:     make(map[string][]string),
		PossiblySamePairs:  pairs,
		Conflicts:          make([]ConflictCluster, 0),
	}
	for _, members := range mentionSortedComponents(components) {
		root := mentionFindRoot(parent, members[0])
		distinctAnchors := mentionCollectDistinctAnchors(members, anchors)
		violated := violations[root]
		if len(distinctAnchors) > 1 || len(violated) > 0 {
			mentionApplyConflict(&res, members, violated)
			continue
		}
		mentionApplyMergedCluster(&res, members, distinctAnchors)
	}
	for canonical, members := range res.ClusterMembers {
		slices.Sort(members)
		res.ClusterMembers[canonical] = slices.Compact(members)
	}
	slices.SortFunc(res.Conflicts, func(a, b ConflictCluster) int {
		if c := mentionCompareStringSlices(a.Members, b.Members); c != 0 {
			return c
		}
		return mentionCompareStringSlices(a.ViolatedLinkIDs, b.ViolatedLinkIDs)
	})
	return res
}
