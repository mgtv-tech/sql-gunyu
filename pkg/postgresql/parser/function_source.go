package parser

import pgquery "github.com/pganalyze/pg_query_go/v6"

// FunctionCallSQL returns the complete source spelling of one AST-recorded
// function call, including its argument list. FunctionCall.Location continues
// to identify the function name only. PostgreSQL's lexer distinguishes quoted
// strings/identifiers and comments from parentheses; no SQL is executed or
// reparsed, and unknown or malformed source positions are rejected.
func (statement *Statement) FunctionCallSQL(call FunctionCall) (string, bool) {
	if statement == nil || call.Location.StartOffset < 0 || call.Location.EndOffset > len(statement.SQL) || call.Location.EndOffset <= call.Location.StartOffset {
		return "", false
	}
	observed := false
	for _, actual := range statement.FunctionCalls {
		if actual.Name == call.Name && actual.QueryBlockID == call.QueryBlockID && actual.Location == call.Location {
			observed = true
			break
		}
	}
	if !observed {
		return "", false
	}
	start := call.Location.StartOffset
	fragment := statement.SQL[start:]
	tokens, err := pgquery.Scan(fragment)
	if err != nil {
		return "", false
	}
	depth := 0
	opened := false
	for _, token := range tokens.Tokens {
		a, b := int(token.GetStart()), int(token.GetEnd())
		if a < 0 || b > len(fragment) || b <= a {
			return "", false
		}
		if token.GetToken() == pgquery.Token_C_COMMENT || token.GetToken() == pgquery.Token_SQL_COMMENT {
			continue
		}
		text := fragment[a:b]
		if !opened {
			if start+a < call.Location.EndOffset {
				continue
			}
			if text != "(" {
				return "", false
			}
			opened = true
			depth = 1
			continue
		}
		switch text {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 {
				return fragment[:b], true
			}
		}
	}
	return "", false
}
