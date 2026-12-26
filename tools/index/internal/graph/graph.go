package graph

// NodeKind represents the type of a code symbol.
type NodeKind string

const (
	KindFunc      NodeKind = "func"
	KindMethod    NodeKind = "method"
	KindType      NodeKind = "type"
	KindStruct    NodeKind = "struct"
	KindInterface NodeKind = "interface"
	KindClass     NodeKind = "class"
	KindVar       NodeKind = "var"
	KindConst     NodeKind = "const"
	KindFile      NodeKind = "file"
)

// EdgeKind represents the type of a relationship between nodes.
type EdgeKind string

const (
	EdgeCalls    EdgeKind = "calls"
	EdgeContains EdgeKind = "contains"
	EdgeImports  EdgeKind = "imports"
)

// Node represents a code symbol (function, class, variable, etc.).
type Node struct {
	ID         int64    `json:"id"`
	Name       string   `json:"name"`
	Kind       NodeKind `json:"kind"`
	File       string   `json:"file"`
	Line       int      `json:"line"`
	EndLine    int      `json:"end_line"`
	PkgPath    string   `json:"pkg_path"`
	Signature  string   `json:"signature,omitempty"`
	Doc        string   `json:"doc,omitempty"`
	Visibility string   `json:"visibility"` // public, private, protected
}

// Edge represents a relationship between two nodes.
type Edge struct {
	ID         int64    `json:"id"`
	FromID     int64    `json:"from_id"`
	ToID       int64    `json:"to_id"`
	Kind       EdgeKind `json:"kind"`
	File       string   `json:"file,omitempty"`
	Line       int      `json:"line,omitempty"`
	CalleeName string   `json:"callee_name,omitempty"` // unresolved callee name for call edges
	ImportPath string   `json:"import_path,omitempty"` // unresolved import path for import edges
}

// FileInfo tracks indexed files and their content hashes.
type FileInfo struct {
	Path        string `json:"path"`
	ContentHash string `json:"content_hash"`
	Language    string `json:"language"`
	MtimeNS     int64  `json:"mtime_ns,omitempty"`
	Size        int64  `json:"size,omitempty"`
}

// Graph is the in-memory code knowledge graph.
type Graph struct {
	ModulePath string // Go module declared at the index root, when known.
	Nodes      map[int64]*Node
	Edges      map[int64]*Edge

	// Indexes for fast lookup
	nodesByName      map[string][]*Node   // name → nodes
	nodesByLowerName map[string][]*Node   // strings.ToLower(name) → nodes
	nodesByPkg       map[string][]*Node   // pkgPath → nodes
	nodesByFile      map[string][]*Node   // file → nodes
	fileLowerPath    map[string]string    // file → strings.ToLower(filepath.ToSlash(file))
	edgesByFrom      map[int64][]*Edge    // fromID → edges
	edgesByTo        map[int64][]*Edge    // toID (>0) → edges
	unresolvedEdges  map[int64]*Edge      // edgeID → edges with ToID == 0 (O(1) insert/delete)
	files            map[string]*FileInfo // path → file info

	nextNodeID int64
	nextEdgeID int64
}

// NewGraph creates an empty graph.
func NewGraph() *Graph {
	return NewGraphWithCapacity(0, 0, 0)
}

// NewGraphWithCapacity creates a graph with pre-sized maps to avoid repeated rehashing during bulk loads.
func NewGraphWithCapacity(nodes, edges, files int) *Graph {
	return &Graph{
		Nodes:            make(map[int64]*Node, nodes),
		Edges:            make(map[int64]*Edge, edges),
		nodesByName:      make(map[string][]*Node, nodes/2),
		nodesByLowerName: make(map[string][]*Node, nodes/2),
		nodesByPkg:       make(map[string][]*Node, files/4),
		nodesByFile:      make(map[string][]*Node, files),
		fileLowerPath:    make(map[string]string, files),
		edgesByFrom:      make(map[int64][]*Edge, nodes/2),
		edgesByTo:        make(map[int64][]*Edge, nodes/4),
		unresolvedEdges:  make(map[int64]*Edge, edges/2),
		files:            make(map[string]*FileInfo, files),
	}
}
