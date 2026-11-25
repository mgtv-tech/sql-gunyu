package explain

import "testing"

func TestValidateExplainSQL(t *testing.T) {
	allowed := []struct {
		name string
		sql  string
	}{
		{name: "simple_select", sql: "SELECT id FROM orders WHERE user_id = 42"},
		{name: "lowercase_select", sql: "select 1"},
		{name: "cte_select", sql: "WITH recent AS (SELECT id FROM orders) SELECT id FROM recent"},
		{name: "cte_update", sql: "WITH recent AS (SELECT id FROM orders) UPDATE orders SET status = 1 WHERE id IN (SELECT id FROM recent)"},
		{name: "update", sql: "UPDATE orders SET status = 'paid' WHERE id = 42"},
		{name: "delete", sql: "DELETE FROM orders WHERE id = 42"},
		{name: "insert", sql: "INSERT INTO orders (id) VALUES (1)"},
		{name: "replace", sql: "REPLACE INTO orders (id) VALUES (1)"},
		{name: "parenthesized_union", sql: "(SELECT id FROM orders) UNION ALL (SELECT id FROM archive)"},
		{name: "nested_parenthesized_select", sql: "((SELECT 1))"},
		{name: "parenthesized_with_comment", sql: "(/* ok */ WITH c AS (SELECT 1) SELECT * FROM c)"},
		{name: "leading_normal_comments", sql: "/* block */ -- line\n# hash\nSELECT id FROM orders"},
		{name: "optimizer_hint", sql: "SELECT /*+ NO_RANGE_OPTIMIZATION(orders idx_user) */ id FROM orders"},
		{name: "trailing_semicolon_and_comments", sql: "SELECT 1; -- ok\n /* done */ "},
		{name: "semicolon_and_conditional_inside_single_quotes", sql: "SELECT 'a; /*!80045 ANALYZE */ b', 'it\\'s ; ok', 'it''s ; ok'"},
		{name: "semicolon_and_conditional_inside_double_quotes", sql: `SELECT "a; /*!80045 ANALYZE */ b", "x\"y;z", "x""y;z"`},
		{name: "semicolon_and_conditional_inside_backticks", sql: "SELECT `col;/*!80045*/`, `a``;b` FROM `orders`"},
		{name: "semicolon_and_conditional_inside_line_comment", sql: "SELECT 1 -- ; /*!80045 ANALYZE */\nFROM orders"},
		{name: "semicolon_inside_block_comment", sql: "SELECT /* ; DROP TABLE x */ 1"},
		{name: "compact_select_syntax", sql: "SELECT(1)"},
		{name: "compact_select_star", sql: "SELECT*FROM orders"},
		{name: "compact_select_comment", sql: "SELECT/*ok*/1"},
		{name: "double_unary_minus", sql: "SELECT --1"},
		{name: "parser_fallback_incomplete_select", sql: "SELECT FROM"},
	}

	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			if err := ValidateExplainSQL(tc.sql); err != nil {
				t.Fatalf("ValidateExplainSQL(%q) = %v, want nil", tc.sql, err)
			}
		})
	}

	rejected := []struct {
		name string
		sql  string
	}{
		{name: "empty", sql: ""},
		{name: "whitespace_only", sql: "   \t\n  "},
		{name: "comments_only", sql: "/* comment */ -- line\n# hash"},
		{name: "leading_semicolon", sql: "; SELECT 1"},
		{name: "explain_analyze", sql: "ANALYZE SELECT SLEEP(60)"},
		{name: "explain_analyze_mixed_case", sql: "AnAlYzE SELECT 1"},
		{name: "explain_analyze_after_block_comment", sql: "/* comment */ ANALYZE SELECT 1"},
		{name: "explain_analyze_after_hint_comment", sql: "/*+ hint */ ANALYZE SELECT 1"},
		{name: "explain_analyze_after_dash_comment", sql: "-- comment\nANALYZE SELECT 1"},
		{name: "explain_analyze_after_hash_comment", sql: "# comment\nANALYZE SELECT 1"},
		{name: "for_connection", sql: "FOR CONNECTION 42"},
		{name: "format_json", sql: "FORMAT=JSON SELECT 1"},
		{name: "format_tree", sql: "FORMAT = TREE SELECT 1"},
		{name: "extended", sql: "EXTENDED SELECT 1"},
		{name: "partitions", sql: "PARTITIONS SELECT 1"},
		{name: "nested_explain", sql: "EXPLAIN SELECT 1"},
		{name: "desc", sql: "DESC orders"},
		{name: "describe", sql: "DESCRIBE orders"},
		{name: "bare_table_show_columns", sql: "orders"},
		{name: "show_tables", sql: "SHOW TABLES"},
		{name: "drop_table", sql: "DROP TABLE orders"},
		{name: "alter_table", sql: "ALTER TABLE orders ADD INDEX idx_a (a)"},
		{name: "set_var", sql: "SET @x = 1"},
		{name: "call_proc", sql: "CALL my_proc()"},
		{name: "keyword_prefix_boundary", sql: "SELECT_FOO 1"},
		{name: "parenthesized_analyze", sql: "(ANALYZE SELECT 1)"},
		{name: "empty_parens", sql: "()"},
		{name: "open_paren_only", sql: "("},
		{name: "mysql_conditional_comment_leading", sql: "/*!80045 ANALYZE */ SELECT SLEEP(60)"},
		{name: "mysql_conditional_comment_high_version", sql: "/*!90000 ANALYZE */ SELECT 1"},
		{name: "mysql_conditional_comment_unversioned", sql: "/*! ANALYZE */ SELECT 1"},
		{name: "mariadb_conditional_comment_upper", sql: "/*M!100500 ANALYZE */ SELECT 1"},
		{name: "mariadb_conditional_comment_lower", sql: "/*m!100500 ANALYZE */ SELECT 1"},
		{name: "mid_query_conditional_comment", sql: "SELECT 1 /*!80045 ; DROP TABLE users */"},
		{name: "trailing_conditional_comment", sql: "SELECT 1; /*!80045 DROP TABLE users */"},
		{name: "multi_statement_drop", sql: "SELECT 1; DROP TABLE users"},
		{name: "multi_statement_select", sql: "SELECT 1; SELECT 2"},
		{name: "double_semicolon", sql: "SELECT 1;;"},
		{name: "escaped_backslash_single_quote_breakout", sql: `SELECT '\\'; DROP TABLE users`},
		{name: "escaped_backslash_double_quote_breakout", sql: `SELECT "\\"; DROP TABLE users`},
		{name: "backslash_does_not_escape_backtick", sql: "SELECT `col\\`; DROP TABLE users`"},
		{name: "unclosed_single_quote", sql: "SELECT 'unclosed"},
		{name: "unclosed_double_quote", sql: `SELECT "unclosed`},
		{name: "unclosed_backtick", sql: "SELECT `unclosed"},
		{name: "unclosed_block_comment", sql: "SELECT 1 /* unclosed"},
		{name: "slash_star_slash_unclosed", sql: "/*/ SELECT 1"},
		{name: "nul_byte_trailing", sql: "SELECT 1\x00"},
		{name: "nul_byte_in_string", sql: "SELECT 'a\x00b'"},
	}

	for _, tc := range rejected {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			if err := ValidateExplainSQL(tc.sql); err == nil {
				t.Fatalf("ValidateExplainSQL(%q) = nil, want error", tc.sql)
			}
		})
	}
}
