"""Opt-in CLI acceptance on fresh local Docker containers, one per dialect.

Usage after authorizing disposable DB creation: python3 tests/release/cli_live.py /path/to/sql-gunyu
"""
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import sys
import tempfile
import time


def check(condition, message):
    if not condition:
        raise RuntimeError(message)


def docker(*args, env=None, sql=None, check_exit=True):
    p = subprocess.run(["docker", *args], env=env, input=sql, text=True,
                       capture_output=True, timeout=180)
    if check_exit:
        check(p.returncode == 0, "Docker operation failed: " + args[0])
    return p


def qualify(binary, dialect, directory):
    mysql = dialect == "mysql"
    port = 3306 if mysql else 5432
    password = secrets.token_hex(20)
    admin_password = secrets.token_hex(20)
    database = "cli_acceptance_test"
    env = dict(os.environ, MYSQL_ROOT_PASSWORD=admin_password, MYSQL_DATABASE=database,
               POSTGRES_PASSWORD=admin_password, POSTGRES_DB=database, MYSQL_PWD=admin_password)
    if mysql:
        image_args = ["-e", "MYSQL_ROOT_PASSWORD", "-e", "MYSQL_DATABASE", "mysql:8.0.46", "--general-log=ON", "--log-output=TABLE"]
    else:
        image_args = ["-e", "POSTGRES_PASSWORD", "-e", "POSTGRES_DB", "postgres:17.10-trixie", "-c", "log_line_prefix=%u: "]
    cid = docker("run", "--pull=never", "-d", "--label", "sql-gunyu.test=cli-live",
                 "-p", f"127.0.0.1::{port}", *image_args, env=env).stdout.strip()
    volumes = set()
    try:
        volumes = json.loads(docker("inspect", "--format", "{{json .Mounts}}", cid).stdout)
        volumes = {mount["Name"] for mount in volumes if mount["Type"] == "volume"}
        client = (["-e", "MYSQL_PWD", cid, "mysql", "-uroot", "-NB", database] if mysql else
                  [cid, "psql", "-XAt", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", database])

        def admin(sql, required=True):
            return docker("exec", "-i", *client, sql=sql, env=env, check_exit=required)

        # Use TCP for readiness so a temporary init-time socket cannot pass.
        if mysql:
            client.extend(["-h", "127.0.0.1"])
        else:
            client[:0] = ["-e", "PGPASSWORD"]
            env["PGPASSWORD"] = admin_password
            client.extend(["-h", "127.0.0.1"])
        for _ in range(90):
            if admin("SELECT 1;", False).returncode == 0:
                break
            time.sleep(1)
        else:
            raise RuntimeError(f"{dialect} failed to become ready")

        reader = "'cli_reader'@'%'" if mysql else "cli_reader"
        create = (f"CREATE USER {reader} IDENTIFIED BY '{password}'" if mysql else
                  f"CREATE ROLE {reader} LOGIN PASSWORD '{password}'")
        admin(f"""
            {create};
            CREATE TABLE visible_rows(id INT PRIMARY KEY, v INT);
            CREATE TABLE restricted_rows(id INT PRIMARY KEY);
            INSERT INTO visible_rows VALUES {",".join(f"({i},{i % 100})" for i in range(1, 4001))};
            INSERT INTO restricted_rows VALUES {",".join(f"({i})" for i in range(1, 4001))};
            GRANT SELECT ON visible_rows TO {reader};
            GRANT SELECT ON restricted_rows TO {reader};
        """)
        admin("ANALYZE TABLE visible_rows, restricted_rows;" if mysql else
              "ANALYZE visible_rows; ANALYZE restricted_rows;")
        if not mysql:
            admin("ALTER ROLE cli_reader SET log_statement='all';")
        hostport = docker("port", cid, f"{port}/tcp").stdout.strip()
        check(hostport.startswith("127.0.0.1:"), "unexpected container port")
        dsn = (f"cli_reader:{password}@tcp({hostport})/{database}" if mysql else
               f"postgres://cli_reader:{password}@{hostport}/{database}?sslmode=disable")
        default_env = "SQL_GUNYU_MYSQL_DSN" if mysql else "SQL_GUNYU_POSTGRES_DSN"
        target = directory / "report.json"

        def audit(sql, expected_rc, flags=(), default=dsn):
            target.unlink(missing_ok=True)
            p = subprocess.run([binary, "analyze", "--dialect", dialect, "--in", "-",
                                "--out", target, "--fail-on", "none", *flags],
                               input=sql, text=True, capture_output=True, timeout=75,
                               env=dict(os.environ, **{default_env: default, "CLI_TEST_DSN": dsn}))
            report = target.read_text() if target.exists() else ""
            check(all(password not in text and dsn not in text for text in (p.stdout, p.stderr, report)),
                  "credential in command output")
            decoded = json.loads(report) if report else {}
            stages = [
                [(stage["id"], stage["status"], stage.get("reason_code"))
                 for stage in statement.get("stages", [])]
                for statement in decoded.get("statements", [])
            ]
            check(p.returncode == expected_rc and report,
                  f"{dialect}: exit {p.returncode}, expected {expected_rc}; stages={stages}; stderr={p.stderr.strip()}")
            return decoded

        select = "SELECT id FROM visible_rows WHERE id=1;"
        restricted = "SELECT id FROM restricted_rows WHERE id=1;"
        for flags, default in [((), dsn), (("--dsn-env", "CLI_TEST_DSN"), "invalid"),
                               (("--dsn", dsn), "invalid")]:
            b = audit(select + restricted, 0, flags, default)
            check(b["summary"]["completed"] == 2 and all(s.get("explain") for s in b["statements"]),
                  "missing native plan for permitted object")

        if not mysql:
            b = audit("SELECT id FROM visible_rows WHERE v=7;", 0)
            recs = b["statements"][0]["recommendations"]
            check(recs and all(r["benefit"]["status"] != "QUANTIFIED" and
                               not (r["benefit"]["assessments"] or []) for r in recs),
                  "default PostgreSQL advice must retain recommendations without quantified benefit")

        admin(f"REVOKE SELECT ON restricted_rows FROM {reader};")
        b = audit(restricted + select, 2)
        denied, healthy = b["statements"]
        check(denied["status"] == "PARTIAL" and denied["errors"] and healthy["status"] == "COMPLETED",
              "permission failure did not preserve partial report or continue")
        check(not denied.get("explain") and healthy.get("explain"),
              "missing or misleading native plan after permission denial")
        check(any(s["id"] == "STATIC_RULES" and s["status"] == "COMPLETED" for s in denied["stages"]),
              "static evidence lost after permission denial")

        # Use a DML-capable role here so an accidental UPDATE is observable.
        admin(f"GRANT UPDATE ON visible_rows TO {reader};")
        inventory = ("SHOW TABLES; SHOW CREATE TABLE visible_rows; SHOW CREATE TABLE restricted_rows;" if mysql else
                     "SELECT tablename FROM pg_tables WHERE schemaname='public' ORDER BY 1;"
                     "SELECT indexdef FROM pg_indexes WHERE schemaname='public' ORDER BY indexname;")
        snapshot = inventory + "SELECT id,v FROM visible_rows ORDER BY id; SELECT id FROM restricted_rows ORDER BY id;"
        before = admin(snapshot).stdout
        directive = "USE other;" if mysql else "SET search_path=pg_catalog;"
        suffix = "SELECT id FROM visible_rows WHERE id=3921;"
        b = audit("UPDATE visible_rows SET v=19 WHERE id=1;\n" + directive + "\n" + suffix, 2)
        check(b["summary"]["recognized"] == 1 and b["statements"][0].get("explain") and
              b["errors"][0]["code"] == "SESSION_DIRECTIVE" and b["errors"][0]["start_line"] == 2,
              "DML plan or session-directive boundary missing")
        check(before == admin(snapshot).stdout, "data or object inventory changed during analysis")
        if mysql:
            logged = admin("SELECT argument FROM mysql.general_log WHERE user_host LIKE 'cli_reader[%'"
                           " AND command_type IN ('Query','Execute','Prepare');").stdout.splitlines()
        else:
            logs = docker("logs", cid)
            logged = re.findall(r"cli_reader: LOG:\s+(?:statement|execute [^:]+): (.*)",
                                logs.stdout + logs.stderr)
        check(any(re.match(r"\s*EXPLAIN\b.*\bUPDATE\s+", sql, re.I) for sql in logged),
              "server log lacks planning-only DML evidence")
        forbidden = r"^\s*(?:(?:UPDATE|INSERT|DELETE|CREATE|ALTER|DROP)\b|EXPLAIN\s+(?:ANALYZE|\([^)]*ANALYZE))"
        check(not any(re.search(forbidden, sql, re.I) for sql in logged),
              "server log contains DML, DDL or EXPLAIN ANALYZE from the audit account")
        check(not any(re.search(r"^\s*(?:USE\s+other\b|SET\s+search_path\s*=\s*pg_catalog\b)", sql, re.I)
                      for sql in logged), "server log contains an input session directive")
        check(not any(suffix.rstrip(";") in sql for sql in logged),
              "server log contains a statement after the input session directive")
        print(f"{dialect}: DSN selection, native plan, permissions, DML and session boundaries passed")
    finally:
        docker("rm", "-fv", cid)
        check(cid not in docker("ps", "-aq", "--no-trunc").stdout.splitlines(), "container cleanup failed")
        check(not volumes.intersection(docker("volume", "ls", "-q").stdout.splitlines()), "volume cleanup failed")


if __name__ == "__main__":
    dialects = sys.argv[2:] or ["mysql", "postgresql"]
    check(all(dialect in ("mysql", "postgresql") for dialect in dialects), "unsupported dialect")
    binary = Path(sys.argv[1]).resolve(strict=True)
    endpoint = os.getenv("DOCKER_HOST") or docker("context", "inspect", "--format", "{{.Endpoints.docker.Host}}").stdout.strip()
    check(endpoint.startswith("unix://"), "requires a local Docker socket")
    with tempfile.TemporaryDirectory() as directory:
        for dialect in dialects:
            qualify(binary, dialect, Path(directory))
