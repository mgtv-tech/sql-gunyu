// Package action defines database-neutral remediation action models.
package action

// ActionKind identifies the kind of remediation an action represents.
type ActionKind string

const (
	// ActionSQLCommand represents a SQL command, such as CREATE INDEX.
	ActionSQLCommand ActionKind = "sql_command"
	// ActionRedisCommand represents a Redis command.
	ActionRedisCommand ActionKind = "redis_command"
	// ActionMongoCommand represents a MongoDB command or operation.
	ActionMongoCommand ActionKind = "mongo_command"
	// ActionConfigChange represents a configuration change.
	ActionConfigChange ActionKind = "config_change"
	// ActionRewrite represents a query or command rewrite.
	ActionRewrite ActionKind = "rewrite"
	// ActionDocumentation represents guidance that is not directly executable.
	ActionDocumentation ActionKind = "documentation"
)

// SugAction describes one remediation action without assuming a SQL-only shape.
type SugAction struct {
	Kind    ActionKind     `json:"kind"`
	Command string         `json:"command,omitempty"`
	Target  string         `json:"target,omitempty"`
	Message string         `json:"message,omitempty"`
	Params  map[string]any `json:"params,omitempty"`
	Meta    map[string]any `json:"meta,omitempty"`
}
