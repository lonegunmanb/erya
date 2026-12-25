package domain

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// DisambiguationKind classifies a relationship between two event identities.
type DisambiguationKind string

const (
	DisambiguationPossiblySame DisambiguationKind = "POSSIBLY_SAME"
	DisambiguationSameAs       DisambiguationKind = "SAME_AS"
	DisambiguationDistinctFrom DisambiguationKind = "DISTINCT_FROM"
)

func (k DisambiguationKind) Valid() bool {
	switch k {
	case DisambiguationPossiblySame, DisambiguationSameAs, DisambiguationDistinctFrom:
		return true
	default:
		return false
	}
}

// EventDisambiguation is an evidenced event identity disambiguation record.
type EventDisambiguation struct {
	ID               string             `json:"id,omitempty"`
	LeftEventID      string             `json:"left_event_id"`
	RightEventID     string             `json:"right_event_id"`
	Kind             DisambiguationKind `json:"kind"`
	Basis            string             `json:"basis"`
	PerspectiveID    string             `json:"perspective_id,omitempty"`
	EvidenceClaimIDs []string           `json:"evidence_claim_ids,omitempty"`
}

func (d EventDisambiguation) Validate() error {
	if strings.TrimSpace(d.LeftEventID) == "" || strings.TrimSpace(d.RightEventID) == "" {
		return fmt.Errorf("%w: event disambiguation requires both event ids", ErrInvalidInput)
	}
	if d.LeftEventID == d.RightEventID {
		return fmt.Errorf("%w: event disambiguation endpoints must differ", ErrInvalidInput)
	}
	if !d.Kind.Valid() {
		return fmt.Errorf("%w: disambiguation kind must be POSSIBLY_SAME, SAME_AS, or DISTINCT_FROM", ErrInvalidInput)
	}
	if strings.TrimSpace(d.Basis) == "" {
		return fmt.Errorf("%w: event disambiguation basis is required", ErrInvalidInput)
	}
	return nil
}

func (d EventDisambiguation) IsSymmetric() bool {
	return d.Kind == DisambiguationSameAs || d.Kind == DisambiguationDistinctFrom
}

// PartOfEdge is a perspective-scoped process composition edge.
type PartOfEdge struct {
	ID            string `json:"id,omitempty"`
	PerspectiveID string `json:"perspective_id,omitempty"`
	ChildID       string `json:"child_id"`
	ParentID      string `json:"parent_id"`
	Basis         string `json:"basis,omitempty"`
}

var ErrPartOfCycle = errors.New("part_of cycle")

func (e PartOfEdge) Validate() error {
	if strings.TrimSpace(e.ChildID) == "" || strings.TrimSpace(e.ParentID) == "" {
		return fmt.Errorf("%w: part_of edge requires child and parent ids", ErrInvalidInput)
	}
	if e.ChildID == e.ParentID {
		return fmt.Errorf("%w: part_of edge %q cannot reference itself", ErrPartOfCycle, e.ChildID)
	}
	return nil
}

// ValidatePartOfEdges rejects cycles within each perspective independently.
func ValidatePartOfEdges(edges []PartOfEdge) error {
	byPerspective := make(map[string][]PartOfEdge)
	perspectives := make(map[string]bool)
	for _, edge := range edges {
		if err := edge.Validate(); err != nil {
			return err
		}
		byPerspective[edge.PerspectiveID] = append(byPerspective[edge.PerspectiveID], edge)
		perspectives[edge.PerspectiveID] = true
	}
	names := make([]string, 0, len(perspectives))
	for perspective := range perspectives {
		names = append(names, perspective)
	}
	sort.Strings(names)
	for _, perspective := range names {
		if err := validatePartOfPerspective(perspective, byPerspective[perspective]); err != nil {
			return err
		}
	}
	return nil
}

func validatePartOfPerspective(perspective string, edges []PartOfEdge) error {
	children := make(map[string][]string)
	nodes := make(map[string]bool)
	for _, edge := range edges {
		children[edge.ParentID] = append(children[edge.ParentID], edge.ChildID)
		nodes[edge.ParentID] = true
		nodes[edge.ChildID] = true
	}
	ordered := make([]string, 0, len(nodes))
	for node := range nodes {
		ordered = append(ordered, node)
	}
	sort.Strings(ordered)
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make(map[string]int, len(nodes))
	var visit func(string) error
	visit = func(node string) error {
		state[node] = visiting
		next := append([]string(nil), children[node]...)
		sort.Strings(next)
		for _, child := range next {
			switch state[child] {
			case visiting:
				return fmt.Errorf("%w: perspective %q closes a cycle through %q", ErrPartOfCycle, perspective, child)
			case unvisited:
				if err := visit(child); err != nil {
					return err
				}
			}
		}
		state[node] = visited
		return nil
	}
	for _, node := range ordered {
		if state[node] == unvisited {
			if err := visit(node); err != nil {
				return err
			}
		}
	}
	return nil
}

// AffectedProcessInstances returns the sorted process instance IDs whose
// membership contains either endpoint of d. Merges (SAME_AS), splits
// (DISTINCT_FROM), and candidate links (POSSIBLY_SAME) share this narrow blast
// radius so callers replay only the returned instances instead of everything.
func AffectedProcessInstances(d EventDisambiguation, processInstances map[string][]string) ([]string, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	affected := make([]string, 0, len(processInstances))
	for instanceID, eventIDs := range processInstances {
		if strings.TrimSpace(instanceID) == "" {
			return nil, fmt.Errorf("%w: process instance id is required", ErrInvalidInput)
		}
		if slices.Contains(eventIDs, d.LeftEventID) || slices.Contains(eventIDs, d.RightEventID) {
			affected = append(affected, instanceID)
		}
	}
	sort.Strings(affected)
	return affected, nil
}

// PartOfView is an immutable perspective-scoped process composition view. It
// retains direct part_of edges with their bases and computes transitive
// ancestors on demand without binding a process view to a state machine.
type PartOfView struct {
	edges []PartOfEdge
}

// BuildPartOfView validates same-perspective acyclicity and freezes a canonical
// copy of the composition edges.
func BuildPartOfView(edges []PartOfEdge) (PartOfView, error) {
	if err := ValidatePartOfEdges(edges); err != nil {
		return PartOfView{}, err
	}
	ordered := make([]PartOfEdge, len(edges))
	copy(ordered, edges)
	sort.SliceStable(ordered, func(i, j int) bool {
		return partOfEdgeOrderKey(ordered[i]) < partOfEdgeOrderKey(ordered[j])
	})
	return PartOfView{edges: ordered}, nil
}

func partOfEdgeOrderKey(edge PartOfEdge) string {
	return edge.PerspectiveID + "\x00" + edge.ChildID + "\x00" + edge.ParentID + "\x00" + edge.ID + "\x00" + edge.Basis
}

// DirectEdges returns the frozen direct composition edges.
func (v PartOfView) DirectEdges() []PartOfEdge {
	out := make([]PartOfEdge, len(v.edges))
	copy(out, v.edges)
	return out
}

// Perspectives returns the sorted perspective IDs present in the view.
func (v PartOfView) Perspectives() []string {
	seen := make(map[string]bool)
	for _, edge := range v.edges {
		seen[edge.PerspectiveID] = true
	}
	return sortedPartOfStrings(seen)
}

// DirectEdgesForPerspective returns the direct edges of one perspective in
// canonical order.
func (v PartOfView) DirectEdgesForPerspective(perspectiveID string) []PartOfEdge {
	out := make([]PartOfEdge, 0)
	for _, edge := range v.edges {
		if edge.PerspectiveID == perspectiveID {
			out = append(out, edge)
		}
	}
	return out
}

// PartOfMembership summarizes one node's membership in one perspective while
// retaining the direct bases supporting it.
type PartOfMembership struct {
	PerspectiveID string   `json:"perspective_id"`
	NodeID        string   `json:"node_id"`
	DirectParents []string `json:"direct_parents,omitempty"`
	Ancestors     []string `json:"ancestors,omitempty"`
	Bases         []string `json:"bases,omitempty"`
}

// Memberships returns the node's membership across every perspective, ordered
// by perspective ID, preserving direct parents, transitive ancestors, and the
// direct bases.
func (v PartOfView) Memberships(nodeID string) []PartOfMembership {
	byPerspective := make(map[string][]PartOfEdge)
	for _, edge := range v.edges {
		if edge.ChildID == nodeID || edge.ParentID == nodeID {
			byPerspective[edge.PerspectiveID] = append(byPerspective[edge.PerspectiveID], edge)
		}
	}
	perspectives := make([]string, 0, len(byPerspective))
	for perspective := range byPerspective {
		perspectives = append(perspectives, perspective)
	}
	sort.Strings(perspectives)
	out := make([]PartOfMembership, 0, len(perspectives))
	for _, perspective := range perspectives {
		directParents := make(map[string]bool)
		bases := make(map[string]bool)
		for _, edge := range byPerspective[perspective] {
			if edge.ChildID != nodeID {
				continue
			}
			directParents[edge.ParentID] = true
			if strings.TrimSpace(edge.Basis) != "" {
				bases[edge.Basis] = true
			}
		}
		out = append(out, PartOfMembership{
			PerspectiveID: perspective,
			NodeID:        nodeID,
			DirectParents: sortedPartOfStrings(directParents),
			Ancestors:     v.ancestorsInPerspective(perspective, nodeID),
			Bases:         sortedPartOfStrings(bases),
		})
	}
	return out
}

// Ancestors returns the transitive part_of parents of childID within one
// perspective, computed on demand and sorted.
func (v PartOfView) Ancestors(perspectiveID, childID string) []string {
	return v.ancestorsInPerspective(perspectiveID, childID)
}

func (v PartOfView) ancestorsInPerspective(perspectiveID, childID string) []string {
	parents := make(map[string][]string)
	for _, edge := range v.edges {
		if edge.PerspectiveID == perspectiveID {
			parents[edge.ChildID] = append(parents[edge.ChildID], edge.ParentID)
		}
	}
	seen := make(map[string]bool)
	stack := append([]string(nil), parents[childID]...)
	for len(stack) > 0 {
		node := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[node] {
			continue
		}
		seen[node] = true
		stack = append(stack, parents[node]...)
	}
	return sortedPartOfStrings(seen)
}

// WithdrawPartOfPerspective removes only the edges belonging to perspectiveID,
// preserving event identities and every other perspective's membership.
func WithdrawPartOfPerspective(edges []PartOfEdge, perspectiveID string) []PartOfEdge {
	out := make([]PartOfEdge, 0, len(edges))
	for _, edge := range edges {
		if edge.PerspectiveID != perspectiveID {
			out = append(out, edge)
		}
	}
	return out
}

// WithdrawPartOfEvent removes only childID's membership in perspectiveID,
// preserving other members of that perspective and all other perspectives.
func WithdrawPartOfEvent(edges []PartOfEdge, perspectiveID, childID string) []PartOfEdge {
	out := make([]PartOfEdge, 0, len(edges))
	for _, edge := range edges {
		if edge.PerspectiveID != perspectiveID || edge.ChildID != childID {
			out = append(out, edge)
		}
	}
	return out
}

func sortedPartOfStrings(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}
