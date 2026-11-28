package main

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

type source struct {
	SQL   string `json:"-"`
	Start int    `json:"start_line"`
	End   int    `json:"end_line"`
}

var invalidEncoding = errors.New("invalid UTF-8")

// Preserve terminal errors consumed by short buffered lookahead.
type terminalReader struct {
	r   io.Reader
	err error
}

func (r *terminalReader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	n, err := r.r.Read(p)
	r.err = err
	return n, err
}

// lexer consumes one independent statement at a time. Only take advances the
// line counter, including inside strings and comments. EOF alone can terminate
// a final statement without a semicolon.
type lexer struct {
	r       *bufio.Reader
	mysql   bool
	line    int
	atStart bool
	buf     strings.Builder
	err     error
}

func newLexer(r io.Reader, dialect string) *lexer {
	return &lexer{r: bufio.NewReader(&terminalReader{r: r}), mysql: dialect == "mysql", line: 1, atStart: true}
}

func (s *lexer) prefix(v string) bool {
	b, _ := s.r.Peek(len(v))
	return string(b) == v
}

func (s *lexer) take() rune {
	if s.err != nil {
		return -1
	}
	r, n, err := s.r.ReadRune()
	if err != nil {
		s.err = err
		return -1
	}
	if r == utf8.RuneError && n == 1 {
		s.err = invalidEncoding
		return -1
	}
	s.buf.WriteRune(r)
	if r == '\n' {
		s.line++
	}
	return r
}

func (s *lexer) peek() rune {
	if s.err != nil {
		return -1
	}
	r, _, err := s.r.ReadRune()
	if err != nil {
		s.err = err
		return -1
	}
	_ = s.r.UnreadRune()
	return r
}

func identStart(r rune) bool {
	return r == '_' || r >= 128 || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
}
func identPart(r rune) bool { return identStart(r) || r >= '0' && r <= '9' }

func (s *lexer) lineComment() bool {
	if !s.prefix("--") {
		return false
	}
	if !s.mysql {
		return true
	}
	b, _ := s.r.Peek(3)
	return len(b) < 3 || b[2] <= 32 || b[2] == 127
}

func (s *lexer) blockComment() bool {
	s.take()
	s.take()
	depth := 1
	for s.err == nil {
		switch {
		case s.prefix("*/"):
			s.take()
			s.take()
			depth--
			if depth == 0 {
				return true
			}
		case !s.mysql && s.prefix("/*"):
			s.take()
			s.take()
			depth++
		default:
			s.take()
		}
	}
	return false
}

func (s *lexer) quoted(q rune, escape bool) bool {
	s.take()
	for s.err == nil {
		switch s.take() {
		case q:
			if s.peek() != q {
				return true
			}
			s.take()
		case '\\':
			if escape {
				s.take()
			}
		}
	}
	return false
}

// An identifier containing '$' is consumed as a word before reaching here.
// A tag can be arbitrarily long, so matching does not use bufio.Peek(len(tag)).
func (s *lexer) dollar() bool {
	start := s.buf.Len()
	s.take()
	if identStart(s.peek()) {
		for identPart(s.peek()) {
			s.take()
		}
	}
	if s.peek() != '$' {
		return true
	}
	s.take()
	tag := s.buf.String()[start:]
	for s.err == nil {
		if s.take() != '$' {
			continue
		}
		matched := true
		for _, r := range tag[1:] {
			if s.peek() != r {
				matched = false
				break
			}
			s.take()
		}
		if matched {
			return true
		}
	}
	return false
}

func sessionWord(word string, mysql bool) bool {
	switch strings.ToUpper(word) {
	case "SET", "BEGIN", "COMMIT", "ROLLBACK", "START", "SAVEPOINT", "RELEASE", "PREPARE", "DEALLOCATE", "LOCK":
		return true
	case "USE", "DELIMITER", "SOURCE", "CONNECT", "UNLOCK":
		return mysql
	case "RESET", "DISCARD", "DECLARE", "END", "ABORT", "LISTEN", "UNLISTEN":
		return !mysql
	}
	return false
}

func (s *lexer) next() (source, string) {
	if s.atStart {
		s.atStart = false
		if s.peek() == '\ufeff' {
			s.take()
		}
	}
	s.buf.Reset()
	stmt := source{}
	last := 0
	firstWord, previous := "", ""
	routine, ruleBody := false, false
	depth := 0
	for {
		line := s.line
		r := s.peek()
		if r < 0 {
			// peek recorded the terminal read error.
			if s.err != io.EOF {
				return s.failure(stmt.Start, "READ_ERROR")
			}
			stmt.SQL = s.buf.String()[:last]
			return stmt, ""
		}
		switch {
		case unicode.IsSpace(r):
			s.take()
			if stmt.Start == 0 {
				s.buf.Reset()
			}
			continue
		case r == '-' && s.lineComment() || s.mysql && r == '#':
			for s.peek() >= 0 && s.peek() != '\n' {
				if s.take() < 0 {
					break
				}
			}
			if stmt.Start == 0 {
				s.buf.Reset()
			}
			continue
		case r == '/' && s.prefix("/*") && !(s.mysql && s.prefix("/*!")):
			if !s.blockComment() {
				return s.failure(stmt.Start, "UNCLOSED_COMMENT", line)
			}
			if stmt.Start == 0 {
				s.buf.Reset()
			}
			continue
		case r == ';' && stmt.Start == 0:
			s.take()
			s.buf.Reset()
			continue
		}
		first := stmt.Start == 0
		if first {
			stmt.Start = line
		}
		start := s.buf.Len()
		word := ""
		switch {
		case r == ';' && (!ruleBody || depth == 0):
			s.take()
			stmt.SQL = s.buf.String()
			stmt.End = line
			return stmt, ""
		case r == '\\':
			return source{Start: stmt.Start}, "SESSION_DIRECTIVE"
		case r == '/' && s.mysql && s.prefix("/*!"):
			if !s.blockComment() {
				return s.failure(stmt.Start, "UNCLOSED_COMMENT")
			}
			body := s.buf.String()[start+3 : s.buf.Len()-2]
			body = strings.TrimSpace(strings.TrimLeft(body, "0123456789"))
			// Version guards depend on the target server. A guarded environment
			// change cannot be ignored even when linting without that version.
			if first {
				token := strings.FieldsFunc(body, func(r rune) bool { return !identPart(r) })
				if len(token) > 0 && sessionWord(token[0], true) {
					return source{Start: line}, "SESSION_DIRECTIVE"
				}
			}
		case r == '\'' || r == '"' || s.mysql && r == '`':
			if !s.quoted(r, s.mysql && r != '`') {
				return s.failure(stmt.Start, "UNCLOSED_QUOTE")
			}
		case !s.mysql && r == '$':
			if !s.dollar() {
				return s.failure(stmt.Start, "UNCLOSED_QUOTE")
			}
		case identPart(r):
			for identPart(s.peek()) || s.peek() == '$' {
				if s.take() < 0 {
					break
				}
			}
			word = strings.ToUpper(s.buf.String()[start:])
			if first {
				firstWord = word
			}
			if first && sessionWord(word, s.mysql) || firstWord == "COPY" && previous == "FROM" && word == "STDIN" {
				return source{Start: stmt.Start}, "SESSION_DIRECTIVE"
			}
			// Stored program bodies with SQL-standard compound statements can
			// contain unquoted semicolons, outside the independent SQL contract.
			if firstWord == "CREATE" {
				switch word {
				case "FUNCTION", "PROCEDURE", "TRIGGER", "EVENT":
					routine = true
				case "RULE":
					ruleBody = !s.mysql
				}
			}
			if routine && word == "BEGIN" {
				return source{Start: stmt.Start}, "COMPOUND_STATEMENT"
			}
			if !s.mysql && word == "E" && s.peek() == '\'' {
				if !s.quoted('\'', true) {
					return s.failure(stmt.Start, "UNCLOSED_QUOTE")
				}
			}
		default:
			if ruleBody {
				switch r {
				case '(':
					depth++
				case ')':
					if depth > 0 {
						depth--
					}
				}
			}
			s.take()
		}
		if s.err != nil && s.err != io.EOF {
			return s.failure(stmt.Start, "READ_ERROR")
		}
		previous = word
		last = s.buf.Len()
		stmt.End = s.line
	}
}

func (s *lexer) failure(start int, fallback string, lines ...int) (source, string) {
	if start == 0 {
		start = s.line
		if len(lines) > 0 {
			start = lines[0]
		}
	}
	switch {
	case errors.Is(s.err, invalidEncoding):
		fallback = "INVALID_UTF8"
	case s.err != nil && s.err != io.EOF:
		fallback = "READ_ERROR"
	}
	return source{Start: start}, fallback
}
