package main

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/require"
)

func TestStatementBoundaries(t *testing.T) {
	for _, tt := range []struct {
		name, dialect, input string
		want                 []source
		code                 string
		line                 int
	}{
		{"mysql", "mysql", "\ufeff# preliminary;\r\n ; -- ok;\r\n SELECT `a;b`, 'it''s;ok'\r\nFROM t; SELECT 2--1;\n/* alone; */\n/*!40100 SELECT 3 */", []source{{"SELECT `a;b`, 'it''s;ok'\r\nFROM t;", 3, 4}, {"SELECT 2--1;", 4, 4}, {"/*!40100 SELECT 3 */", 6, 6}}, "", 0},
		{"pg", "postgresql", "-- ;\n/* a /* b */ c */ SELECT $x$one;\ntwo$x$, $$;$$, \"a;b\", E'a\\';b'; SELECT foo$tag$\n-- trailing", []source{{"SELECT $x$one;\ntwo$x$, $$;$$, \"a;b\", E'a\\';b';", 2, 3}, {"SELECT foo$tag$", 3, 3}}, "", 0},
		{"ordinary pg string", "postgresql", `SELECT '\'; SELECT 2`, []source{{`SELECT '\';`, 1, 1}, {"SELECT 2", 1, 1}}, "", 0},
		{"unclosed", "postgresql", "SELECT 1;\nSELECT\n $q$;", []source{{"SELECT 1;", 1, 1}}, "UNCLOSED_QUOTE", 2},
		{"unclosed comment", "mysql", ";\n/*\nabc", nil, "UNCLOSED_COMMENT", 2},
		{"encoding", "mysql", "SELECT 1;\n-- bad \xff", []source{{"SELECT 1;", 1, 1}}, "INVALID_UTF8", 2},
		{"use", "mysql", "SELECT 'USE db;';\n USE other; SELECT 3", []source{{"SELECT 'USE db;';", 1, 1}}, "SESSION_DIRECTIVE", 2},
		{"versioned set", "mysql", "/*!40101 SET sql_mode='' */; SELECT 1", nil, "SESSION_DIRECTIVE", 1},
		{"delimiter", "mysql", "-- hi\nDELIMITER $$\n", nil, "SESSION_DIRECTIVE", 2},
		{"search path", "postgresql", "\nSET /*x*/ search_path=x; select 1", nil, "SESSION_DIRECTIVE", 2},
		{"psql", "postgresql", "\n\\c other\nselect 1;", nil, "SESSION_DIRECTIVE", 2},
		{"copy stdin", "postgresql", "COPY x FROM STDIN;\n1;\n\\.", nil, "SESSION_DIRECTIVE", 1},
		{"copy file", "postgresql", "COPY x FROM 'stdin';", []source{{"COPY x FROM 'stdin';", 1, 1}}, "", 0},
		{"empty", "postgresql", "\ufeff -- x\n; /* hi */", nil, "", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newLexer(iotest.OneByteReader(strings.NewReader(tt.input)), tt.dialect)
			for _, expected := range tt.want {
				got, err := s.next()
				require.Empty(t, err)
				require.Equal(t, expected, got)
			}
			got, code := s.next()
			require.Equal(t, tt.code, code)
			require.Equal(t, tt.line, got.Start)
			require.Empty(t, got.SQL)
		})
	}
}

func TestInterruptedInputPreservesOnlyTerminatedStatements(t *testing.T) {
	for _, tail := range []string{"", "SELECT 2", "/*", "-", "'quoted'"} {
		r := io.MultiReader(strings.NewReader("select 1;\n"+tail), iotest.ErrReader(errors.New("read interrupted")))
		s := newLexer(r, "mysql")
		got, code := s.next()
		require.Empty(t, code)
		require.Equal(t, "select 1;", got.SQL)
		got, code = s.next()
		require.Equal(t, "READ_ERROR", code)
		require.Equal(t, 2, got.Start)
	}
}

func TestCompoundBoundaries(t *testing.T) {
	s := newLexer(strings.NewReader("CREATE RULE log_changes AS ON UPDATE TO t DO ALSO (INSERT INTO journal VALUES (1); INSERT INTO journal VALUES (2)); SELECT 3;"), "postgresql")
	got, code := s.next()
	require.Empty(t, code)
	require.True(t, strings.HasSuffix(got.SQL, "VALUES (2));"))
	got, code = s.next()
	require.Empty(t, code)
	require.Equal(t, "SELECT 3;", got.SQL)
	s = newLexer(strings.NewReader("CREATE FUNCTION f() RETURNS int BEGIN ATOMIC SELECT 1; END; SELECT 3;"), "postgresql")
	got, code = s.next()
	require.Equal(t, "COMPOUND_STATEMENT", code)
	require.Equal(t, 1, got.Start)
}
