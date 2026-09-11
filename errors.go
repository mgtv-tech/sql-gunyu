package sqlgunyu

import "errors"

// ErrExplainUnsupported indicates that a valid statement is outside the
// connected EXPLAIN analysis pipeline's supported statement types.
var ErrExplainUnsupported = errors.New("statement does not support EXPLAIN analysis")
