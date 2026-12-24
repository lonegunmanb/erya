package domain

import (
	"errors"
	"fmt"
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
