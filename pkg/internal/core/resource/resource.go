// Package resource defines database-neutral resource references.
package resource

// ResourceKind identifies the kind of database resource being referenced.
type ResourceKind string

const (
	// ResourceDatabase identifies a database.
	ResourceDatabase ResourceKind = "database"
	// ResourceSchema identifies a schema or namespace.
	ResourceSchema ResourceKind = "schema"
	// ResourceTable identifies a relational table.
	ResourceTable ResourceKind = "table"
	// ResourceCollection identifies a document collection.
	ResourceCollection ResourceKind = "collection"
	// ResourceKeyspace identifies a keyspace.
	ResourceKeyspace ResourceKind = "keyspace"
	// ResourceIndex identifies an index.
	ResourceIndex ResourceKind = "index"
)

// ResourceRef identifies a database resource without binding to one engine.
type ResourceRef struct {
	Engine string       `json:"engine,omitempty"`
	Kind   ResourceKind `json:"kind"`
	Names  []string     `json:"names,omitempty"`
}
