package explain

import (
	"errors"
	"fmt"
	"strings"
)

// ValidateExplainSQL enforces the lexical safety boundary for SQL interpolated
// after "EXPLAIN " or "EXPLAIN FORMAT=JSON ". It ensures that:
//   - the input contains no NUL bytes,
//   - no MySQL (/*!...*/) or MariaDB (/*M!...*/) executable conditional comments
//     appear outside quoted literals, quoted identifiers, or line comments
//     (ordinary /* ... */ comments and /*+ ... */ optimizer hints remain allowed),
//   - all quotes and block comments are properly closed,
//   - at most one SQL statement is present (optional single trailing semicolon),
//   - the first non-comment token starts an explainable statement (SELECT, WITH,
//     UPDATE, DELETE, INSERT, REPLACE, or parenthesized SELECT/WITH), blocking
//     EXPLAIN modifiers such as ANALYZE, FOR CONNECTION, FORMAT=..., EXTENDED,
//     PARTITIONS, and bare table names (EXPLAIN tbl -> SHOW COLUMNS).
func ValidateExplainSQL(sql string) error {
	if strings.IndexByte(sql, 0) >= 0 {
		return errors.New("SQL contains NUL byte")
	}

	n := len(sql)
	i := 0
	seenFirstToken := false
	pendingParenStarter := false
	seenSemicolon := false

	for i < n {
		b := sql[i]

		// Skip ASCII whitespace.
		if isASCIIWhitespace(b) {
			i++
			continue
		}

		// Line comment: # ...
		if b == '#' {
			i = skipLineComment(sql, i+1)
			continue
		}

		// Line comment: -- followed by whitespace/control character or EOF.
		if b == '-' && i+1 < n && sql[i+1] == '-' && (i+2 == n || sql[i+2] <= ' ') {
			i = skipLineComment(sql, i+2)
			continue
		}

		// Block comment: /* ... */
		if b == '/' && i+1 < n && sql[i+1] == '*' {
			if isExecutableConditionalComment(sql, i) {
				return errors.New("SQL contains executable conditional comment")
			}
			end := strings.Index(sql[i+2:], "*/")
			if end < 0 {
				return errors.New("SQL contains unclosed block comment")
			}
			i = i + 2 + end + 2
			continue
		}

		// Any non-whitespace, non-comment token after a statement terminator
		// indicates multiple statements.
		if seenSemicolon {
			return errors.New("SQL contains multiple statements")
		}

		// Statement terminator.
		if b == ';' {
			if !seenFirstToken {
				return errors.New("SQL statement is empty")
			}
			seenSemicolon = true
			i++
			continue
		}

		// Leading token validation.
		if !seenFirstToken {
			if b == '(' {
				seenFirstToken = true
				pendingParenStarter = true
				i++
				continue
			}
			word, next := scanASCIIWord(sql, i)
			if word == "" || !isExplainableLeadingKeyword(word) {
				return fmt.Errorf("leading SQL token %q is not eligible for read-only EXPLAIN", leadingTokenLabel(sql, i, word))
			}
			seenFirstToken = true
			i = next
			continue
		}

		if pendingParenStarter {
			if b == '(' {
				i++
				continue
			}
			word, next := scanASCIIWord(sql, i)
			if word == "" || !isExplainableParenKeyword(word) {
				return fmt.Errorf("parenthesized leading SQL token %q is not eligible for read-only EXPLAIN", leadingTokenLabel(sql, i, word))
			}
			pendingParenStarter = false
			i = next
			continue
		}

		// Quoted strings and identifiers.
		switch b {
		case '\'', '"':
			next, err := skipQuotedString(sql, i, b)
			if err != nil {
				return err
			}
			i = next
		case '`':
			next, err := skipBacktickIdentifier(sql, i)
			if err != nil {
				return err
			}
			i = next
		default:
			i++
		}
	}

	if !seenFirstToken || pendingParenStarter {
		return errors.New("SQL contains no explainable statement")
	}
	return nil
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
}

func skipLineComment(sql string, i int) int {
	if nl := strings.IndexByte(sql[i:], '\n'); nl >= 0 {
		return i + nl + 1
	}
	return len(sql)
}

func isExecutableConditionalComment(sql string, start int) bool {
	// start points at '/' of "/*".
	if start+2 < len(sql) && sql[start+2] == '!' {
		return true
	}
	if start+3 < len(sql) && (sql[start+2] == 'M' || sql[start+2] == 'm') && sql[start+3] == '!' {
		return true
	}
	return false
}

func scanASCIIWord(sql string, start int) (string, int) {
	i := start
	for i < len(sql) && isWordByte(sql[i]) {
		i++
	}
	return sql[start:i], i
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '_' || b == '$' || b >= 0x80
}

func isExplainableLeadingKeyword(word string) bool {
	switch strings.ToUpper(word) {
	case "SELECT", "WITH", "UPDATE", "DELETE", "INSERT", "REPLACE":
		return true
	default:
		return false
	}
}

func isExplainableParenKeyword(word string) bool {
	switch strings.ToUpper(word) {
	case "SELECT", "WITH":
		return true
	default:
		return false
	}
}

func leadingTokenLabel(sql string, start int, word string) string {
	if word != "" {
		return word
	}
	return sql[start : start+1]
}

func skipQuotedString(sql string, start int, quote byte) (int, error) {
	n := len(sql)
	for i := start + 1; i < n; i++ {
		switch sql[i] {
		case '\\':
			i++
			if i >= n {
				return 0, errors.New("SQL contains unclosed quoted string")
			}
		case quote:
			if i+1 < n && sql[i+1] == quote {
				i++
				continue
			}
			return i + 1, nil
		}
	}
	return 0, errors.New("SQL contains unclosed quoted string")
}

func skipBacktickIdentifier(sql string, start int) (int, error) {
	n := len(sql)
	for i := start + 1; i < n; i++ {
		if sql[i] == '`' {
			if i+1 < n && sql[i+1] == '`' {
				i++
				continue
			}
			return i + 1, nil
		}
	}
	return 0, errors.New("SQL contains unclosed quoted identifier")
}
