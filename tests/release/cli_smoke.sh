#!/usr/bin/env bash
# Exercise the distributed executable from an empty directory, without a DSN.
set -euo pipefail
cli=$1
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
export SQL_GUNYU_MYSQL_DSN=invalid SQL_GUNYU_POSTGRES_DSN=invalid
version=$("$cli" --version)
if [[ $# -eq 2 ]]; then
  test "$version" = "sql-gunyu $2"
fi
printf '%s\n' "$version"
for dialect in mysql postgresql; do
  "$cli" lint --dialect "$dialect" --in - --out clean.json <<< 'SELECT 1;'
  rc=0
  "$cli" lint --dialect "$dialect" --in - --out gate.json <<< 'SELECT id FROM t WHERE id = NULL;' || rc=$?
  test "$rc" = 1
  python3 - "$dialect" <<'PY'
import json, sys
with open("clean.json") as f:
    assert json.load(f)["summary"]["gate"] == "PASSED"
with open("gate.json") as f:
    report = json.load(f)
expected = {"mysql": "WHERE_COMPARE_NULL", "postgresql": "NULL_COMPARISON"}
assert report["schema_version"] == "sql-gunyu-cli/v1"
assert report["summary"]["gate"] == "BLOCKED"
assert any(issue["code"] == expected[sys.argv[1]] for issue in report["statements"][0]["issues"])
PY
done
