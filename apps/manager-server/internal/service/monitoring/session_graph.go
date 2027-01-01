package monitoring

import (
	"context"
	"strings"

	usageeventrepo "github.com/seakee/cpa-manager-plus/apps/manager-server/internal/repository/usageevent"
)

const (
	maxSessionGraphNodes = 60_000
	maxSessionGraphEdges = 120_000
	maxSessionInputBytes = 48 << 20
)

type sessionAnomalies uint8

const (
	sessionMissingParent sessionAnomalies = 1 << iota
	sessionCycle
	sessionCrossRoot
	sessionMultipleParents
	sessionUntrusted
)

const invalidSessionAncestry = sessionMissingParent | sessionCycle | sessionCrossRoot

var sessionAnomalyNames = [...]struct {
	flag sessionAnomalies
	name string
}{
	{sessionMissingParent, "missing_parent"},
	{sessionCycle, "cycle"},
	{sessionCrossRoot, "cross_root"},
	{sessionMultipleParents, "multiple_parents"},
	{sessionUntrusted, "untrusted_session"},
}

func (a sessionAnomalies) names() []string {
	names := []string{}
	for _, entry := range sessionAnomalyNames {
		if a&entry.flag != 0 {
			names = append(names, entry.name)
		}
	}
	return names
}

func (a sessionAnomalies) count(m map[string]int64) {
	for _, entry := range sessionAnomalyNames {
		if a&entry.flag != 0 {
			m[entry.name]++
		}
	}
}

type sessionNode struct {
	identity  usageeventrepo.SessionIdentity
	observed  bool
	parents   map[*sessionNode]struct{}
	children  []*sessionNode
	flags     sessionAnomalies
	reachable bool
	pending   int
	root      *sessionNode
	parent    *sessionNode
	depth     int
	own       sessionTotals
	inclusive sessionTotals
	ref       string
}

type sessionGraph struct {
	nodes map[usageeventrepo.SessionIdentity]*sessionNode
	edges int
	bytes int
}

func (g *sessionGraph) node(id usageeventrepo.SessionIdentity) (*sessionNode, error) {
	if existing := g.nodes[id]; existing != nil {
		return existing, nil
	}
	g.bytes += len(id.SessionID) + len(id.KeyDigest) + 384
	if len(g.nodes) == maxSessionGraphNodes || g.bytes > maxSessionInputBytes {
		return nil, ErrSessionQueryBudget
	}
	node := &sessionNode{identity: id}
	g.nodes[id] = node
	return node, nil
}

func (g *sessionGraph) add(edge usageeventrepo.SessionEdge) error {
	child, err := g.node(edge.Identity)
	if err != nil {
		return err
	}
	child.observed = true
	if edge.InvalidParent {
		child.flags |= sessionMissingParent
		return nil
	}
	if edge.ParentID == "" {
		return nil
	}
	parent, err := g.node(usageeventrepo.SessionIdentity{KeyDigest: edge.Identity.KeyDigest, SessionID: edge.ParentID})
	if err != nil {
		return err
	}
	if _, exists := child.parents[parent]; exists {
		return nil
	}
	if g.edges == maxSessionGraphEdges {
		return ErrSessionQueryBudget
	}
	g.edges++
	g.bytes += 64 // parent-set entry plus the reverse edge used during resolution
	if child.parents == nil {
		child.parents = make(map[*sessionNode]struct{})
	}
	child.parents[parent] = struct{}{}
	if len(child.parents) > 1 {
		child.flags |= sessionMultipleParents
	}
	return nil
}

// resolve batches the ancestor closure in memory after the bounded edge pass.
// Topological order makes root agreement and cycle rejection linear in graph
// size, without recursion or one database lookup per ancestor.
func (g *sessionGraph) resolve(ctx context.Context, seedCount int, seedAt func(int) *sessionNode) ([]*sessionNode, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var reachable []*sessionNode
	include := func(node *sessionNode) {
		if !node.reachable {
			node.reachable = true
			reachable = append(reachable, node)
		}
	}
	for i := range seedCount {
		include(seedAt(i))
	}
	var ordered []*sessionNode
	for i := 0; i < len(reachable); i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		node := reachable[i]
		node.pending = len(node.parents)
		for parent := range node.parents {
			include(parent)
			parent.children = append(parent.children, node)
		}
		if !node.observed {
			node.flags |= sessionMissingParent
		}
		if node.pending == 0 {
			if node.flags&invalidSessionAncestry == 0 {
				node.root = node
			}
			ordered = append(ordered, node)
		}
	}
	for i := 0; i < len(ordered); i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		parent := ordered[i]
		for _, child := range parent.children {
			child.flags |= parent.flags & invalidSessionAncestry
			if parent.root != nil {
				if child.root == nil {
					child.root = parent.root
				} else if child.root != parent.root {
					child.flags |= sessionCrossRoot
				}
				// Only used if every observed parent resolves to the same root.
				if child.parent == nil || parent.depth < child.parent.depth ||
					(parent.depth == child.parent.depth && parent.identity.SessionID < child.parent.identity.SessionID) {
					child.parent = parent
				}
			}
			child.pending--
			if child.pending == 0 {
				if child.flags&invalidSessionAncestry != 0 {
					child.root = nil
				} else {
					child.depth = child.parent.depth + 1
				}
				ordered = append(ordered, child)
			}
		}
	}

	// Leftovers are in or behind a cycle and cannot establish a root. Preserve
	// other proven failures in that upstream closure using monotone propagation.
	var blocked []*sessionNode
	for _, node := range reachable {
		if node.pending > 0 {
			node.root = nil
			node.flags |= sessionCycle
			blocked = append(blocked, node)
		}
	}
	for i := 0; i < len(blocked); i++ {
		node := blocked[i]
		for _, child := range node.children {
			flags := node.flags & invalidSessionAncestry &^ child.flags
			if flags != 0 {
				child.flags |= flags
				blocked = append(blocked, child)
			}
		}
	}
	return ordered, nil
}

func compareSessionIdentity(a, b usageeventrepo.SessionIdentity) int {
	if n := strings.Compare(a.KeyDigest, b.KeyDigest); n != 0 {
		return n
	}
	return strings.Compare(a.SessionID, b.SessionID)
}
