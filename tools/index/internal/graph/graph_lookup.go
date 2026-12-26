package graph

import (
	"iter"
	"maps"
	"strings"
)

// Files iterates over indexed file metadata.
func (g *Graph) Files() iter.Seq[*FileInfo] { return maps.Values(g.files) }

// FileCount returns the number of indexed file metadata entries.
func (g *Graph) FileCount() int {
	return len(g.files)
}

// EdgeFromCount returns the number of indexed outgoing edges for a node.
func (g *Graph) EdgeFromCount(nodeID int64) int {
	return len(g.edgesByFrom[nodeID])
}

// EdgeToCount returns the number of indexed incoming edges for a node.
func (g *Graph) EdgeToCount(nodeID int64) int {
	if nodeID == 0 {
		return len(g.unresolvedEdges)
	}
	return len(g.edgesByTo[nodeID])
}

// HasFileInfo reports whether indexed file metadata exists for path.
func (g *Graph) HasFileInfo(path string) bool {
	_, ok := g.files[path]
	return ok
}

// FileInfo returns indexed file metadata for path, if present.
func (g *Graph) FileInfo(path string) *FileInfo {
	return g.files[path]
}

// HasFileNodes distinguishes a parsed file (even an empty one has a file
// node) from a metadata-only entry waiting for parsing.
func (g *Graph) HasFileNodes(path string) bool {
	return len(g.nodesByFile[path]) != 0
}

// FindNodesByName finds nodes matching a name (case-insensitive substring).
func (g *Graph) FindNodesByName(name string) []*Node {
	var result []*Node
	lower := strings.ToLower(name)
	for key, nodes := range g.nodesByLowerName {
		if strings.Contains(key, lower) {
			result = append(result, nodes...)
		}
	}
	return result
}

// FindNodesByFile finds nodes in files matching a path fragment.
func (g *Graph) FindNodesByFile(name string) []*Node {
	var result []*Node
	for file, nodes := range g.nodesByFile {
		if strings.Contains(file, name) {
			result = append(result, nodes...)
		}
	}
	if len(result) > 15 {
		result = result[:15]
	}
	return result
}

func (g *Graph) nodesFromEdges(id int64, kind EdgeKind) []*Node {
	var result []*Node
	for _, e := range g.edgesByTo[id] {
		if e.Kind == kind {
			if n, ok := g.Nodes[e.FromID]; ok {
				result = append(result, n)
			}
		}
	}
	return result
}

func (g *Graph) nodesToEdges(id int64, kind EdgeKind) []*Node {
	var result []*Node
	for _, e := range g.edgesByFrom[id] {
		if e.Kind == kind {
			if n, ok := g.Nodes[e.ToID]; ok {
				result = append(result, n)
			}
		}
	}
	return result
}

func (g *Graph) firstFromEdge(id int64, kind EdgeKind) *Node {
	for _, e := range g.edgesByTo[id] {
		if e.Kind == kind {
			if n, ok := g.Nodes[e.FromID]; ok {
				return n
			}
		}
	}
	return nil
}

// GetCallers returns all nodes that call the given node.
func (g *Graph) GetCallers(nodeID int64) []*Node { return g.nodesFromEdges(nodeID, EdgeCalls) }

// GetCallees returns all nodes called by the given node.
func (g *Graph) GetCallees(nodeID int64) []*Node { return g.nodesToEdges(nodeID, EdgeCalls) }

// GetChildren returns all nodes contained by the given node.
func (g *Graph) GetChildren(nodeID int64) []*Node { return g.nodesToEdges(nodeID, EdgeContains) }

// GetParent returns the node that contains the given node.
func (g *Graph) GetParent(nodeID int64) *Node { return g.firstFromEdge(nodeID, EdgeContains) }

// QueryDeps returns dependencies for a package.
func (g *Graph) QueryDeps(pkgPath string) []string {
	pkgNodes := g.nodesByPkg[pkgPath]
	if len(pkgNodes) == 0 {
		return nil
	}
	deps := make(map[string]bool)
	for _, n := range pkgNodes {
		for _, e := range g.edgesByFrom[n.ID] {
			if e.Kind == EdgeImports {
				if to, ok := g.Nodes[e.ToID]; ok && to.PkgPath != pkgPath {
					deps[to.PkgPath] = true
				}
			}
		}
	}
	if len(deps) == 0 {
		return nil
	}
	result := make([]string, 0, len(deps))
	for d := range deps {
		result = append(result, d)
	}
	return result
}

// QueryFile finds files matching a path fragment.
func (g *Graph) QueryFile(name string) []FileInfo {
	var result []FileInfo
	lower := strings.ToLower(name)
	for path, lowerPath := range g.fileLowerPath {
		if strings.Contains(lowerPath, lower) {
			result = append(result, FileInfo{Path: path})
		}
	}
	return result
}
