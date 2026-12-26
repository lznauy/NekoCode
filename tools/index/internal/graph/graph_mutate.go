package graph

import (
	"path/filepath"
	"slices"
	"strings"
)

// AddNode adds a node to the graph and returns its ID.
func (g *Graph) AddNode(n *Node) int64 {
	if n.ID == 0 {
		g.nextNodeID++
		n.ID = g.nextNodeID
	} else if old, exists := g.Nodes[n.ID]; exists {
		g.removeNodeFromIndexes(old)
	}
	g.Nodes[n.ID] = n
	g.nodesByName[n.Name] = append(g.nodesByName[n.Name], n)
	lower := strings.ToLower(n.Name)
	g.nodesByLowerName[lower] = append(g.nodesByLowerName[lower], n)
	g.nodesByPkg[n.PkgPath] = append(g.nodesByPkg[n.PkgPath], n)
	if len(g.nodesByFile[n.File]) == 0 {
		g.fileLowerPath[n.File] = strings.ToLower(filepath.ToSlash(n.File))
	}
	g.nodesByFile[n.File] = append(g.nodesByFile[n.File], n)
	if n.ID >= g.nextNodeID {
		g.nextNodeID = n.ID
	}
	return n.ID
}

// AddEdge adds an edge to the graph and returns its ID.
func (g *Graph) AddEdge(e *Edge) int64 {
	if e.ID == 0 {
		g.nextEdgeID++
		e.ID = g.nextEdgeID
	} else if old, exists := g.Edges[e.ID]; exists {
		g.removeEdgeFromIndexes(old)
	}
	g.Edges[e.ID] = e
	g.edgesByFrom[e.FromID] = append(g.edgesByFrom[e.FromID], e)
	if e.ToID == 0 {
		g.unresolvedEdges[e.ID] = e
	} else {
		g.edgesByTo[e.ToID] = append(g.edgesByTo[e.ToID], e)
	}
	if e.ID >= g.nextEdgeID {
		g.nextEdgeID = e.ID
	}
	return e.ID
}

func (g *Graph) removeNodeFromIndexes(n *Node) {
	id := n.ID
	nodes := g.nodesByName[n.Name]
	for i, nd := range nodes {
		if nd.ID == id {
			nodes = append(nodes[:i], nodes[i+1:]...)
			if len(nodes) == 0 {
				delete(g.nodesByName, n.Name)
			} else {
				g.nodesByName[n.Name] = nodes
			}
			break
		}
	}
	lower := strings.ToLower(n.Name)
	lowerNodes := g.nodesByLowerName[lower]
	for i, nd := range lowerNodes {
		if nd.ID == id {
			lowerNodes = append(lowerNodes[:i], lowerNodes[i+1:]...)
			if len(lowerNodes) == 0 {
				delete(g.nodesByLowerName, lower)
			} else {
				g.nodesByLowerName[lower] = lowerNodes
			}
			break
		}
	}
	pkgNodes := g.nodesByPkg[n.PkgPath]
	for i, nd := range pkgNodes {
		if nd.ID == id {
			pkgNodes = append(pkgNodes[:i], pkgNodes[i+1:]...)
			if len(pkgNodes) == 0 {
				delete(g.nodesByPkg, n.PkgPath)
			} else {
				g.nodesByPkg[n.PkgPath] = pkgNodes
			}
			break
		}
	}
	nodes = g.nodesByFile[n.File]
	for i, nd := range nodes {
		if nd.ID == id {
			nodes = append(nodes[:i], nodes[i+1:]...)
			if len(nodes) == 0 {
				delete(g.nodesByFile, n.File)
				delete(g.fileLowerPath, n.File)
			} else {
				g.nodesByFile[n.File] = nodes
			}
			break
		}
	}
}

func (g *Graph) removeEdgeFromIndexes(e *Edge) {
	fromEdges := g.edgesByFrom[e.FromID]
	for i, edge := range fromEdges {
		if edge.ID == e.ID {
			fromEdges = append(fromEdges[:i], fromEdges[i+1:]...)
			if len(fromEdges) == 0 {
				delete(g.edgesByFrom, e.FromID)
			} else {
				g.edgesByFrom[e.FromID] = fromEdges
			}
			break
		}
	}
	if e.ToID == 0 {
		delete(g.unresolvedEdges, e.ID)
		return
	}
	toEdges := g.edgesByTo[e.ToID]
	for i, edge := range toEdges {
		if edge.ID == e.ID {
			toEdges = append(toEdges[:i], toEdges[i+1:]...)
			if len(toEdges) == 0 {
				delete(g.edgesByTo, e.ToID)
			} else {
				g.edgesByTo[e.ToID] = toEdges
			}
			break
		}
	}
}

// RemoveNode removes a node and all its edges.
func (g *Graph) RemoveNode(id int64) {
	n, ok := g.Nodes[id]
	if !ok {
		return
	}
	g.removeNodeFromIndexes(n)

	for _, e := range g.edgesByFrom[id] {
		delete(g.Edges, e.ID)
		if e.ToID == 0 {
			delete(g.unresolvedEdges, e.ID)
			continue
		}
		toEdges := g.edgesByTo[e.ToID]
		for i, edge := range toEdges {
			if edge.ID == e.ID {
				toEdges = append(toEdges[:i], toEdges[i+1:]...)
				if len(toEdges) == 0 {
					delete(g.edgesByTo, e.ToID)
				} else {
					g.edgesByTo[e.ToID] = toEdges
				}
				break
			}
		}
	}
	for _, e := range g.edgesByTo[id] {
		delete(g.Edges, e.ID)
		fromEdges := g.edgesByFrom[e.FromID]
		for i, edge := range fromEdges {
			if edge.ID == e.ID {
				fromEdges = append(fromEdges[:i], fromEdges[i+1:]...)
				if len(fromEdges) == 0 {
					delete(g.edgesByFrom, e.FromID)
				} else {
					g.edgesByFrom[e.FromID] = fromEdges
				}
				break
			}
		}
	}
	delete(g.edgesByFrom, id)
	delete(g.edgesByTo, id)
	delete(g.Nodes, id)
}

// RemoveFileNodes removes all nodes and edges from a specific file.
func (g *Graph) RemoveFileNodes(file string) {
	nodes := g.nodesByFile[file]
	if len(nodes) > 0 {
		nodes = append([]*Node(nil), nodes...)
		for _, n := range nodes {
			g.RemoveNode(n.ID)
		}
	}
	delete(g.nodesByFile, file)
	delete(g.fileLowerPath, file)
	delete(g.files, file)
}

// SetFileInfo records indexed file metadata in the graph.
func (g *Graph) SetFileInfo(path, hash, lang string) {
	g.SetFileInfoWithStat(path, hash, lang, 0, 0)
}

// SetFileInfoWithStat records indexed file metadata including stat signature.
func (g *Graph) SetFileInfoWithStat(path, hash, lang string, mtimeNS, size int64) {
	g.files[path] = &FileInfo{Path: path, ContentHash: hash, Language: lang, MtimeNS: mtimeNS, Size: size}
}

// ResolveEdgeTargets moves changed references between incoming-edge lists.
func (g *Graph) ResolveEdgeTargets(target func(*Edge) int64) {
	var moved []*Edge
	for id, incoming := range g.edgesByTo {
		remaining := slices.DeleteFunc(incoming, func(e *Edge) bool {
			to := target(e)
			if to == id {
				return false
			}
			e.ToID = to
			moved = append(moved, e)
			return true
		})
		if len(remaining) == 0 {
			delete(g.edgesByTo, id)
		} else {
			g.edgesByTo[id] = remaining
		}
	}
	for edgeID, e := range g.unresolvedEdges {
		to := target(e)
		if to == 0 {
			continue
		}
		e.ToID = to
		delete(g.unresolvedEdges, edgeID)
		moved = append(moved, e)
	}
	// Append only after all original lists have been visited.
	for _, e := range moved {
		if e.ToID == 0 {
			g.unresolvedEdges[e.ID] = e
		} else {
			g.edgesByTo[e.ToID] = append(g.edgesByTo[e.ToID], e)
		}
	}
}

// NextIDs returns unused identifiers for staging a file without mutating the
// live graph. The caller must serialize staging and publishing the file.
func (g *Graph) NextIDs() (node, edge int64) {
	return g.nextNodeID + 1, g.nextEdgeID + 1
}

// DetachFileReferences keeps named references from other files available for
// rebinding when a target file is replaced or removed.
func (g *Graph) DetachFileReferences(file string) {
	for _, n := range g.nodesByFile[file] {
		remaining := slices.DeleteFunc(g.edgesByTo[n.ID], func(e *Edge) bool {
			source := g.Nodes[e.FromID]
			if source == nil || source.File == file || (e.CalleeName == "" && e.ImportPath == "") {
				return false
			}
			e.ToID = 0
			g.unresolvedEdges[e.ID] = e
			return true
		})
		if len(remaining) == 0 {
			delete(g.edgesByTo, n.ID)
		} else {
			g.edgesByTo[n.ID] = remaining
		}
	}
}
