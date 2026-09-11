package parser

import (
	"strconv"
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

func distinctOnFingerprints(sql string, nodes []*pgquery.Node) []string {
	result := make([]string, 0, len(nodes))
	for _, node := range nodes {
		if node == nil || node.GetNode() == nil {
			continue
		}
		if fingerprint := expressionFingerprint(sql, node); fingerprint != "" {
			result = append(result, fingerprint)
		}
	}
	return result
}

func orderByFingerprints(sql string, nodes []*pgquery.Node) []string {
	result := make([]string, 0, len(nodes))
	for _, node := range nodes {
		sort := node.GetSortBy()
		if sort == nil {
			continue
		}
		if fingerprint := expressionFingerprint(sql, sort.GetNode()); fingerprint != "" {
			result = append(result, fingerprint)
		}
	}
	return result
}

func expressionFingerprint(sql string, node *pgquery.Node) string {
	if node == nil {
		return ""
	}
	if column := node.GetColumnRef(); column != nil {
		ref, ok := convertColumnReference(sql, column)
		if !ok {
			return ""
		}
		parts := make([]string, 0, 3)
		for _, identifier := range []Identifier{ref.Schema, ref.Relation, ref.Column} {
			if identifier.Value == "" {
				continue
			}
			parts = append(parts, fingerprintIdentifier(identifier))
		}
		return strings.Join(parts, ".")
	}
	if function := node.GetFuncCall(); function != nil {
		parts := make([]string, 0, len(function.GetFuncname()))
		for _, name := range function.GetFuncname() {
			if value := name.GetString_(); value != nil {
				parts = append(parts, strings.ToLower(value.GetSval()))
			}
		}
		args := make([]string, 0, len(function.GetArgs()))
		for _, arg := range function.GetArgs() {
			args = append(args, expressionFingerprint(sql, arg))
		}
		return strings.Join(parts, ".") + "(" + strings.Join(args, ",") + ")"
	}
	if cast := node.GetTypeCast(); cast != nil {
		return expressionFingerprint(sql, cast.GetArg()) + "::" + ddlTypeName(cast.GetTypeName())
	}
	if expr := node.GetAExpr(); expr != nil {
		return expressionFingerprint(sql, expr.GetLexpr()) + expressionOperator(expr) + expressionFingerprint(sql, expr.GetRexpr())
	}
	if constant := node.GetAConst(); constant != nil {
		if sval := constant.GetSval(); sval != nil {
			return "'" + sval.GetSval() + "'"
		}
		if integer := constant.GetIval(); integer != nil {
			return strconv.FormatInt(int64(integer.GetIval()), 10)
		}
	}
	return ""
}

func fingerprintIdentifier(identifier Identifier) string {
	if identifier.Quoted {
		return `"` + strings.ReplaceAll(identifier.Value, `"`, `""`) + `"`
	}
	return strings.ToLower(identifier.Value)
}
