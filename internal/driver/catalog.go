package driver

// NodeKind identifies a node in the unified object explorer hierarchy.
type NodeKind string

const (
	NodeDatabase     NodeKind = "database"
	NodeSchema       NodeKind = "schema"
	NodeTable        NodeKind = "table"
	NodeView         NodeKind = "view"
	NodeMatView      NodeKind = "matview"
	NodeVirtualTable NodeKind = "virtual_table"
	NodeShadowTable  NodeKind = "shadow_table"
	NodePartition    NodeKind = "partition"
	NodeIndex        NodeKind = "index"
	NodeTrigger      NodeKind = "trigger"
	NodeRoutine      NodeKind = "routine"
	NodeSequence     NodeKind = "sequence"
	NodeCollection   NodeKind = "collection"
	NodeGridFS       NodeKind = "gridfs"
	NodeKeyGroup     NodeKind = "key_group"
	NodeKey          NodeKind = "key"
	NodeFolder       NodeKind = "folder"
)

// CatalogPath uniformly addresses any object across two-level (MySQL/SQLite) or three-level (PG) engines.
type CatalogPath struct {
	Catalog   string   `json:"catalog,omitempty"`   // MySQL DB / PG database / SQLite main|attached alias
	Namespace string   `json:"namespace,omitempty"` // PG schema (public, archive...)
	Kind      NodeKind `json:"kind,omitempty"`
	Name      string   `json:"name,omitempty"`
}

// CatalogNode represents a lazy-loaded node returned by EngineDriver.ListChildren.
type CatalogNode struct {
	Path          CatalogPath       `json:"path"`
	ParentName    string            `json:"parentName,omitempty"`
	DisplayName   string            `json:"displayName"`
	Badges        []string          `json:"badges,omitempty"`
	Actions       []string          `json:"actions,omitempty"`
	HasChildren   bool              `json:"hasChildren"`
	ChildrenCount int               `json:"childrenCount,omitempty"`
	Meta          map[string]string `json:"meta,omitempty"`
}
