#!/usr/bin/env python3
"""Export ai-gateway logs into an AI-evals friendly baseline dataset.

The script is intentionally dependency-free. It calls psql and expects one
row_to_json object per line, then normalizes logs.other into stable fields.
"""

from __future__ import annotations

import argparse
import csv
import datetime as dt
import hashlib
import json
import os
import re
import shlex
import subprocess
import sys
from collections import defaultdict
from pathlib import Path
from typing import Any

LOG_TYPE_CONSUME = 2
LOG_TYPE_ERROR = 5
SECRET_RE = re.compile(r"(sk-[A-Za-z0-9_-]+|pk-[A-Za-z0-9_-]+|Bearer\s+[A-Za-z0-9._-]+)")
DEFAULT_PSQL_COMMAND = "docker exec -i postgres psql -U root -d new-api"


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="Export logs table baseline records for AI-evals.")
    parser.add_argument("--psql-command", default=os.getenv("AI_GATEWAY_PSQL_COMMAND", DEFAULT_PSQL_COMMAND), help="Command used to run psql. Default: docker exec -i postgres psql -U root -d new-api")
    parser.add_argument("--start-timestamp", type=int, default=0, help="Inclusive Unix timestamp filter.")
    parser.add_argument("--end-timestamp", type=int, default=0, help="Inclusive Unix timestamp filter.")
    parser.add_argument("--since-hours", type=int, default=0, help="Alternative to --start-timestamp: export logs from now - N hours.")
    parser.add_argument("--limit", type=int, default=10000, help="Maximum rows to export. Use 0 for no limit.")
    parser.add_argument("--types", default="2,5", help="Comma-separated log types. Defaults to consume,error: 2,5")
    parser.add_argument("--username", default="", help="Optional username filter.")
    parser.add_argument("--group", default="", help="Optional token/group filter.")
    parser.add_argument("--model", default="", help="Optional model_name filter.")
    parser.add_argument("--issue-iid", default="", help="Optional issue_iid filter after normalization.")
    parser.add_argument("--trace-id", default="", help="Optional trace_id filter after normalization.")
    parser.add_argument("--project", default="", help="Optional project/project_path filter after normalization.")
    parser.add_argument("--include-content", action="store_true", help="Include redacted logs.content. Disabled by default.")
    parser.add_argument("--format", choices=("jsonl", "csv"), default="jsonl")
    parser.add_argument("--output", default="", help="Output records path. Defaults to exports/ai_evals/log_baseline_<timestamp>.<format>")
    parser.add_argument("--summary-output", default="", help="Output summary JSON path. Defaults next to records output.")
    parser.add_argument("--stdout", action="store_true", help="Write records to stdout instead of a file.")
    return parser.parse_args()


def sql_quote(value: str) -> str:
    return "'" + value.replace("'", "''") + "'"


def parse_log_types(value: str) -> list[int]:
    types: list[int] = []
    for item in value.split(","):
        item = item.strip()
        if not item:
            continue
        types.append(int(item))
    return types or [LOG_TYPE_CONSUME, LOG_TYPE_ERROR]


def build_sql(args: argparse.Namespace) -> str:
    start_ts = args.start_timestamp
    if args.since_hours > 0 and start_ts <= 0:
        start_ts = int(dt.datetime.now(dt.timezone.utc).timestamp()) - args.since_hours * 3600
    end_ts = args.end_timestamp

    where = ["type in (" + ",".join(str(t) for t in parse_log_types(args.types)) + ")"]
    if start_ts > 0:
        where.append(f"created_at >= {start_ts}")
    if end_ts > 0:
        where.append(f"created_at <= {end_ts}")
    if args.username:
        where.append("username = " + sql_quote(args.username))
    if args.group:
        where.append('"group" = ' + sql_quote(args.group))
    if args.model:
        where.append("model_name = " + sql_quote(args.model))

    limit = "" if args.limit <= 0 else f"limit {args.limit}"
    return f"""
select row_to_json(t)::text
from (
  select id, user_id, created_at, type, content, username, token_name,
         model_name, quota, prompt_tokens, completion_tokens, use_time,
         is_stream, channel_id, token_id, "group", request_id,
         upstream_request_id, other
  from logs
  where {' and '.join(where)}
  order by id asc
  {limit}
) t;
""".strip()


def run_psql_json_lines(psql_command: str, sql: str) -> list[dict[str, Any]]:
    command = shlex.split(psql_command) + ["-At", "-c", sql]
    proc = subprocess.run(command, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False)
    if proc.returncode != 0:
        raise RuntimeError(f"psql failed with exit {proc.returncode}: {proc.stderr.strip()}")
    rows: list[dict[str, Any]] = []
    for line in proc.stdout.splitlines():
        line = line.strip()
        if not line:
            continue
        rows.append(json.loads(line))
    return rows


def parse_other(value: Any) -> dict[str, Any]:
    if not value:
        return {}
    if isinstance(value, dict):
        return value
    if not isinstance(value, str):
        return {}
    try:
        parsed = json.loads(value)
    except json.JSONDecodeError:
        return {}
    return parsed if isinstance(parsed, dict) else {}


def nested_get(data: dict[str, Any], paths: list[tuple[str, ...]]) -> Any:
    for path in paths:
        current: Any = data
        for key in path:
            if not isinstance(current, dict) or key not in current:
                current = None
                break
            current = current[key]
        if current not in (None, ""):
            return current
    return None


def redact(value: str) -> str:
    return SECRET_RE.sub("[REDACTED]", value)


def content_hash(value: str) -> str:
    return hashlib.sha256(value.encode("utf-8", errors="ignore")).hexdigest()[:16]


def iso_from_timestamp(ts: int) -> str:
    return dt.datetime.fromtimestamp(ts, tz=dt.timezone.utc).isoformat().replace("+00:00", "Z")


def normalize(row: dict[str, Any], include_content: bool) -> dict[str, Any]:
    other = parse_other(row.get("other"))
    trace = nested_get(other, [("trace",)])
    if not isinstance(trace, dict):
        trace = {}

    log_type = int(row.get("type") or 0)
    prompt_tokens = int(row.get("prompt_tokens") or 0)
    completion_tokens = int(row.get("completion_tokens") or 0)
    status_code = nested_get(other, [("status_code",), ("error", "status_code")])
    error_code = nested_get(other, [("error_code",), ("error", "code")])
    error_type = nested_get(other, [("error_type",), ("error", "type")])

    project = nested_get(other, [
        ("project",), ("project_path",), ("gitlab_project",),
        ("metadata", "project"), ("metadata", "project_path"),
        ("trace", "project"),
    ])
    issue_iid = nested_get(other, [
        ("issue_iid",), ("gitlab_issue_iid",), ("issue", "iid"),
        ("metadata", "issue_iid"), ("trace", "issue_iid"),
    ])
    run_id = nested_get(other, [
        ("run_id",), ("agent_run_id",), ("metadata", "run_id"),
        ("trace", "run_id"),
    ])

    content = str(row.get("content") or "")
    record: dict[str, Any] = {
        "log_id": row.get("id"),
        "log_type": log_type,
        "log_type_name": "consume" if log_type == LOG_TYPE_CONSUME else "error" if log_type == LOG_TYPE_ERROR else "other",
        "created_at": row.get("created_at"),
        "created_at_iso": iso_from_timestamp(int(row.get("created_at") or 0)) if row.get("created_at") else "",
        "user_id": row.get("user_id"),
        "username": row.get("username") or "",
        "token_id": row.get("token_id"),
        "token_name": row.get("token_name") or "",
        "group": row.get("group") or "",
        "model_name": row.get("model_name") or "",
        "channel_id": row.get("channel_id"),
        "request_id": row.get("request_id") or "",
        "upstream_request_id": row.get("upstream_request_id") or "",
        "trace_id": trace.get("trace_id") or other.get("trace_id") or "",
        "span_id": trace.get("span_id") or other.get("span_id") or "",
        "traceparent": trace.get("traceparent") or other.get("traceparent") or "",
        "project": project or "",
        "issue_iid": str(issue_iid) if issue_iid not in (None, "") else "",
        "run_id": str(run_id) if run_id not in (None, "") else "",
        "prompt_tokens": prompt_tokens,
        "completion_tokens": completion_tokens,
        "total_tokens": prompt_tokens + completion_tokens,
        "quota": int(row.get("quota") or 0),
        "use_time_seconds": int(row.get("use_time") or 0),
        "is_stream": bool(row.get("is_stream")),
        "request_path": other.get("request_path") or "",
        "request_conversion": other.get("request_conversion") or [],
        "billing_source": other.get("billing_source") or "",
        "status_code": int(status_code) if str(status_code or "").isdigit() else None,
        "error_code": str(error_code or ""),
        "error_type": str(error_type or ""),
        "success": log_type == LOG_TYPE_CONSUME,
        "has_trace": bool(trace.get("trace_id") or other.get("trace_id")),
        "content_hash": content_hash(content) if content else "",
    }
    if include_content:
        record["content"] = redact(content)
    return record


def record_matches_filters(record: dict[str, Any], args: argparse.Namespace) -> bool:
    if args.issue_iid and record.get("issue_iid") != args.issue_iid:
        return False
    if args.trace_id and record.get("trace_id") != args.trace_id:
        return False
    if args.project and record.get("project") != args.project:
        return False
    return True


def default_output_path(fmt: str) -> Path:
    stamp = dt.datetime.now().strftime("%Y%m%d%H%M%S")
    return Path("exports") / "ai_evals" / f"log_baseline_{stamp}.{fmt}"


def write_jsonl(path: Path | None, records: list[dict[str, Any]]) -> None:
    target = sys.stdout if path is None else path.open("w", encoding="utf-8")
    try:
        for record in records:
            target.write(json.dumps(record, ensure_ascii=False, sort_keys=True) + "\n")
    finally:
        if path is not None:
            target.close()


def write_csv(path: Path | None, records: list[dict[str, Any]]) -> None:
    if not records:
        if path is not None:
            path.write_text("", encoding="utf-8")
        return
    fieldnames = sorted(records[0].keys())
    target = sys.stdout if path is None else path.open("w", encoding="utf-8", newline="")
    try:
        writer = csv.DictWriter(target, fieldnames=fieldnames)
        writer.writeheader()
        writer.writerows(records)
    finally:
        if path is not None:
            target.close()


def build_summary(records: list[dict[str, Any]]) -> dict[str, Any]:
    dimensions: dict[str, dict[str, Any]] = defaultdict(lambda: {
        "calls": 0,
        "errors": 0,
        "prompt_tokens": 0,
        "completion_tokens": 0,
        "quota": 0,
        "traced_calls": 0,
    })
    for record in records:
        key = "|".join([
            str(record.get("username") or ""),
            str(record.get("project") or ""),
            str(record.get("issue_iid") or ""),
            str(record.get("model_name") or ""),
        ])
        item = dimensions[key]
        item["username"] = record.get("username") or ""
        item["project"] = record.get("project") or ""
        item["issue_iid"] = record.get("issue_iid") or ""
        item["model_name"] = record.get("model_name") or ""
        item["calls"] += 1
        item["errors"] += 0 if record.get("success") else 1
        item["prompt_tokens"] += int(record.get("prompt_tokens") or 0)
        item["completion_tokens"] += int(record.get("completion_tokens") or 0)
        item["quota"] += int(record.get("quota") or 0)
        item["traced_calls"] += 1 if record.get("has_trace") else 0

    rows = list(dimensions.values())
    for item in rows:
        calls = item["calls"] or 1
        item["error_rate"] = round(item["errors"] / calls, 6)
        item["trace_coverage"] = round(item["traced_calls"] / calls, 6)

    return {
        "generated_at": dt.datetime.now(dt.timezone.utc).isoformat().replace("+00:00", "Z"),
        "record_count": len(records),
        "total_calls": len(records),
        "error_count": sum(1 for record in records if not record.get("success")),
        "trace_coverage": round(sum(1 for record in records if record.get("has_trace")) / len(records), 6) if records else 0,
        "dimensions": sorted(rows, key=lambda item: (item.get("username", ""), item.get("project", ""), item.get("issue_iid", ""), item.get("model_name", ""))),
    }


def main() -> int:
    args = parse_args()
    rows = run_psql_json_lines(args.psql_command, build_sql(args))
    records = [normalize(row, args.include_content) for row in rows]
    records = [record for record in records if record_matches_filters(record, args)]

    output_path = None if args.stdout else Path(args.output) if args.output else default_output_path(args.format)
    if output_path is not None:
        output_path.parent.mkdir(parents=True, exist_ok=True)

    if args.format == "jsonl":
        write_jsonl(output_path, records)
    else:
        write_csv(output_path, records)

    summary_path = None
    if not args.stdout:
        summary_path = Path(args.summary_output) if args.summary_output else output_path.with_suffix(".summary.json")
        summary_path.write_text(json.dumps(build_summary(records), ensure_ascii=False, indent=2, sort_keys=True) + "\n", encoding="utf-8")

    if not args.stdout:
        print(json.dumps({
            "records": str(output_path),
            "summary": str(summary_path),
            "record_count": len(records),
        }, ensure_ascii=False, sort_keys=True))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
