#!/usr/bin/env bash
set -euo pipefail

image=${1:-sql-gunyu-demo:local}
cid=
cleanup() {
    status=$?
    if [[ -n "$cid" ]]; then
        if (( status != 0 )); then docker logs "$cid" >&2 || true; fi
        docker rm --force --volumes "$cid" >/dev/null
    fi
}
trap cleanup EXIT

SECONDS=0
cid=$(docker run --detach --memory=512m --publish 127.0.0.1::8080 "$image")
url="http://$(docker port "$cid" 8080/tcp)"
for (( attempt = 0; attempt < 120; attempt++ )); do
    if page=$(curl --silent --fail --max-time 1 "$url/"); then break; fi
    if [[ $(docker inspect --format '{{.State.Running}}' "$cid") != true ]]; then
        exit 1
    fi
    sleep 0.5
done
[[ "$page" == *"5000 rows"* && "$page" == *"2000 rows"* && "$page" == *"120000 rows"* && "$page" == *"180000 rows"* && "$page" == *"CREATE TABLE"* && "$page" == *"sql-more-complex"* && "$page" == *"sql-simpler"* ]]
printf 'Fresh container ready in %s seconds\n' "$SECONDS"
docker stats --no-stream --format 'Idle memory: {{.MemUsage}}' "$cid"

query="SELECT *
FROM orders
WHERE tenant_id = 1001
  AND status = 'PAID'
  AND DATE(created_at) >= '2026-04-01'
ORDER BY created_at DESC
LIMIT 20;"
analyze() {
    jq -nc --arg sql "$1" '{sql: $sql}' |
        curl --silent --show-error --fail --max-time 12 -H 'Content-Type: application/json' --data-binary @- "$url/analyze?lang=${2:-en}"
}
report=$(analyze "$query")
jq -e '
  .explain.rows as $plan
  | [.recommendations[].actions[] | select(.kind == "INDEX") | .definition.index.keys | map(.column)] as $indexes
  | select(.context.engine_version | startswith("8.4."))
  | select(.context.language == "en")
  | select(.execution.status == "COMPLETED")
  | select(any(.issues[]; .code == "WHERE_OP_ON_COLUMN" and .source == "AST"
          and .clause == "WHERE" and .column == "created_at"))
  | select(any(.issues[]; .code == "SELECT_STAR" and .source == "AST"))
  | select(any(.tables[]; .identity.name == "orders" and ([.structure.indexes[].name] == ["PRIMARY"])))
  | select(($plan | length) == 1 and any($plan[];
      .relation_label == "orders" and .native_method == "ALL" and
      .rows_examined > 0 and ((.index_used // "") | . == "" or . == "NULL")))
  | select(($indexes | length) > 0 and all($indexes[];
      length == 3 and .[2] == "created_at" and (.[0:2] | sort) == ["status", "tenant_id"]))
  | select(any(.recommendations[].benefit.assessments[].metrics[];
      .metric == "MODEL_COST" and .status == "COMPARABLE" and .candidate < .baseline))
  | {mysql: .context.engine_version, status: .execution.status,
     static_findings: [.issues[] | select(.source == "AST") | {code, column}],
     native_plan: ($plan | map({relation: .relation_label, access: .native_method, index: .index_used, estimated_rows: .rows_examined, extra})),
     recommended_index_keys: $indexes}
' <<< "$report"

analyze "$query" zh | jq -e '
  .context.language == "zh"
  and any(.recommendations[]; .kind == "INDEX" and (.title.text | test("[一-龥]")))
  and any(.issues[]; .code == "WHERE_OP_ON_COLUMN" and (.title.text | test("[一-龥]")))
' >/dev/null

# A point lookup should already use the primary key.
analyze 'SELECT name, region FROM customers WHERE id = 2000;' | jq -e '
  any(.explain.rows[]; .relation_label == "customers" and .index_used == "PRIMARY")
  and (all(.recommendations[].actions[]; .kind != "INDEX"))
' >/dev/null

# A 3-table JOIN across orders, order_items, and products should complete cleanly.
join_query="SELECT o.id AS order_id,
       p.sku,
       oi.quantity,
       oi.unit_price,
       o.created_at
FROM orders o
INNER JOIN order_items oi ON oi.order_id = o.id
INNER JOIN products p ON p.id = oi.product_id
WHERE o.tenant_id = 1001
  AND o.status = 'PAID'
  AND p.category = 'Electronics'
ORDER BY o.created_at DESC
LIMIT 30;"
analyze "$join_query" | jq -e '
  .execution.status == "COMPLETED"
  and ((.explain.rows | length) == 3)
  and any(.tables[]; .identity.name == "order_items")
  and any(.tables[]; .identity.name == "products")
' >/dev/null
if peak=$(docker exec "$cid" sh -c 'cat /sys/fs/cgroup/memory.peak 2>/dev/null || cat /sys/fs/cgroup/memory/memory.max_usage_in_bytes' 2>/dev/null); then
    printf 'Peak container memory through smoke test: %s bytes\n' "$peak"
fi
docker stop "$cid" >/dev/null
[[ $(docker inspect --format '{{.State.ExitCode}}' "$cid") == 0 ]]
