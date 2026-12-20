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

type mentionCannotLink struct {
	id    string
	left  string
	right string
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
	anchors := mentionCollectAnchors(l, asOfSeq, ids)
	cannotLinks := mentionCollectCannotLinks(l, linkIDs)
	return mentionBuildResolution(components, anchors, cannotLinks, pairs)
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
		for i, arg := range claim.ArgMentionIDs {
			if claimArgIsScalar(claim, i) {
				continue
			}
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

func mentionCollectCannotLinks(l SpaceLedger, linkIDs []string) []mentionCannotLink {
	links := make([]mentionCannotLink, 0)
	for _, id := range linkIDs {
		link := l.MentionLinks[id]
		if link.Kind != MentionCannotLink {
			continue
		}
		links = append(links, mentionCannotLink{id: id, left: link.LeftMentionID, right: link.RightMentionID})
	}
	return links
}

func mentionCollectAnchors(l SpaceLedger, asOfSeq uint64, universe map[string]bool) map[string]string {
	anchors := make(map[string]string)
	for id, mention := range l.Mentions {
		if !universe[id] || !evidenceWithinSeq(mention.Seq, asOfSeq) {
			continue
		}
		if !evidenceIsBlank(mention.HoistedAnchor) {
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

func mentionDistinctAnchors(members []string, anchors map[string]string) []string {
	distinct := make([]string, 0)
	for _, member := range members {
		if anchor, ok := anchors[member]; ok && !evidenceIsBlank(anchor) {
			distinct = append(distinct, anchor)
		}
	}
	slices.Sort(distinct)
	return slices.Compact(distinct)
}

func mentionInternalViolations(members []string, cannotLinks []mentionCannotLink) []string {
	memberSet := make(map[string]bool, len(members))
	for _, member := range members {
		memberSet[member] = true
	}
	violated := make([]string, 0)
	for _, link := range cannotLinks {
		if memberSet[link.left] && memberSet[link.right] {
			violated = append(violated, link.id)
		}
	}
	slices.Sort(violated)
	return slices.Compact(violated)
}

func mentionNormalizedMembers(members []string) []string {
	out := slices.Clone(members)
	slices.Sort(out)
	return slices.Compact(out)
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

func mentionApplyMergedCluster(res *MentionResolution, canonical string, members []string) {
	for _, member := range members {
		res.CanonicalByMention[member] = canonical
	}
	res.ClusterMembers[canonical] = slices.Clone(members)
}

func mentionApplyForcedConflict(
	res *MentionResolution,
	forced map[string]bool,
	members []string,
	violated []string,
) {
	normalized := mentionNormalizedMembers(members)
	mentionApplyConflict(res, normalized, violated)
	for _, member := range normalized {
		forced[member] = true
	}
}

func mentionBuildGroups(
	components [][]string,
	anchors map[string]string,
	forced map[string]bool,
) map[string][]string {
	groups := make(map[string][]string, len(components))
	for _, members := range components {
		if forced[members[0]] {
			continue
		}
		canonical := members[0]
		distinct := mentionDistinctAnchors(members, anchors)
		if len(distinct) == 1 && !forced[distinct[0]] {
			canonical = distinct[0]
		}
		groups[canonical] = append(groups[canonical], members...)
	}
	return groups
}

func mentionSortedGroupKeys(groups map[string][]string) []string {
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func mentionFindViolatingGroup(
	groups map[string][]string,
	canonicals []string,
	cannotLinks []mentionCannotLink,
) (string, []string, []string, bool) {
	for _, canonical := range canonicals {
		members := mentionNormalizedMembers(groups[canonical])
		violated := mentionInternalViolations(members, cannotLinks)
		if len(violated) > 0 {
			return canonical, members, violated, true
		}
	}
	return "", nil, nil, false
}

func mentionBuildResolution(
	components map[string][]string,
	anchors map[string]string,
	cannotLinks []mentionCannotLink,
	pairs [][2]string,
) MentionResolution {
	res := MentionResolution{
		CanonicalByMention: make(map[string]string),
		ClusterMembers:     make(map[string][]string),
		PossiblySamePairs:  pairs,
		Conflicts:          make([]ConflictCluster, 0),
	}
	sorted := mentionSortedComponents(components)
	remaining := make([][]string, 0, len(sorted))
	forced := make(map[string]bool)
	for _, members := range sorted {
		if len(mentionDistinctAnchors(members, anchors)) > 1 {
			violated := mentionInternalViolations(members, cannotLinks)
			mentionApplyForcedConflict(&res, forced, members, violated)
			continue
		}
		remaining = append(remaining, members)
	}
	for {
		groups := mentionBuildGroups(remaining, anchors, forced)
		canonicals := mentionSortedGroupKeys(groups)
		_, members, violated, found := mentionFindViolatingGroup(groups, canonicals, cannotLinks)
		if found {
			mentionApplyForcedConflict(&res, forced, members, violated)
			continue
		}
		for _, canonical := range canonicals {
			mentionApplyMergedCluster(&res, canonical, mentionNormalizedMembers(groups[canonical]))
		}
		break
	}
	slices.SortFunc(res.Conflicts, func(a, b ConflictCluster) int {
		if c := mentionCompareStringSlices(a.Members, b.Members); c != 0 {
			return c
		}
		return mentionCompareStringSlices(a.ViolatedLinkIDs, b.ViolatedLinkIDs)
	})
	return res
}
