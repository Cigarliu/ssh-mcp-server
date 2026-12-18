"""Opt-in, isolated loopback regression. Run through the harness in QA.md."""
import concurrent.futures
import json
import os
import socket
import sqlite3
import tempfile
import time
from pathlib import Path

import qa_stdio as q


def test(d):
    q.d = d
    q.cfg = d / "settings.yaml"
    db = d / "db"
    host = dict(
        host="127.0.0.1",
        username=os.environ["SSHMCP_LOCAL_SSH_USER"],
        port=int(os.environ["SSHMCP_LOCAL_SSH_PORT"]),
        private_key_path=os.environ["SSHMCP_LOCAL_SSH_KEY"],
        description="QA device",
    )
    config = dict(
        state=dict(database_path=str(db)),
        ssh=dict(jump_hosts={"behind": "lab"}),
        hosts={key: host for key in ("lab", "second", "behind")},
    )
    q.cfg.write_text(json.dumps(config))
    a, b = q.start(), q.start()
    target = d / "stable's 中文.txt"
    original = b"\xef\xbb\xbfhello\r\nline 2\r\n"
    target.write_bytes(original)
    path = {"path": str(target)}
    read = q.ok(a, "remote_read", **path)
    profiles = q.rpc(b, "tools/call", {"name": "connection_list",
                      "arguments": {"compact": True, "include_shared": True}}, 10)
    lab = next(p for p in profiles["structuredContent"]["connections"] if p["connection_id"] == "lab")
    assert lab["active_on_machine"] and not lab["active"], lab
    assert read["line_ending"] == "CRLF" and read["encoding"] == "utf-8-bom"
    args = dict(**path, expected_revision=read["revision"],
                edits=[dict(old_text="hello", new_text="edited")])
    preview = q.ok(b, "remote_edit", **args, dry_run=True)
    assert "diff" in preview and target.read_bytes() == original
    with concurrent.futures.ThreadPoolExecutor(2) as pool:
        replies = list(pool.map(lambda p: q.call(p, "remote_edit", **args), (a, b)))
    assert sum(bool(x.get("isError")) for x in replies) == 1, replies
    assert "VERSION_CONFLICT" in str(replies)
    assert target.read_bytes() == original.replace(b"hello", b"edited")
    print("cross-process automatic open / stale edit / BOM and CRLF: pass")
    result = q.ok(a, "connection_open", transport="ssh", forward_port=host["port"])
    assert "files" in result["capabilities"] and result["environment"]["os"] == "Linux", result
    with socket.create_connection(("127.0.0.1", result["local_port"]), 4) as tunnel:
        assert tunnel.recv(128).startswith(b"SSH-2.0-")
    assert q.ok(a, "ssh_exec", connection_id="behind", command="printf hop")["stdout"] == "hop"
    batch = q.rpc(a, "tools/call", {"name":"ssh_exec", "arguments":{
        "connection_ids":["lab","second"],"command":"printf ok"}}, 8)
    assert [r["result"]["stdout"] for r in batch["structuredContent"]["results"]] == ["ok","ok"], batch
    print("loopback forwarding / jump / batch: pass")
    manual = q.call(a, "ssh_exec", command="sudo id -u")
    assert manual["isError"] and "USE_SUDO_FLAG" in str(manual)
    guard = q.call(a, "ssh_exec", command="id -u", sudo=True)
    if os.environ.get("SSHMCP_TEST_REAL_SUDO") == "1":
        assert guard["structuredContent"]["stdout"].strip() == "0", guard
        print("real non-interactive sudo id -u: pass")
        # Even if sudo does not prompt, the payload must see EOF on stdin.
        os.environ["SSHMCP_DUMMY_SUDO"] = "fixture-only-sentinel"
        config["ssh"]["sudo_password_env"] = {"lab": "SSHMCP_DUMMY_SUDO"}
        q.cfg.write_text(json.dumps(config))
        managed = q.start()
        response = q.ok(managed, "ssh_exec", command="if read -r line; then exit 7; fi; id -u", sudo=True)
        assert response["stdout"].strip() == "0" and "fixture-only" not in str(response)
        q.close(managed)
        del config["ssh"]["sudo_password_env"]
        q.cfg.write_text(json.dumps(config))
        print("real NOPASSWD with managed test secret and payload EOF: pass")
    else:
        assert guard.get("isError") and "SUDO_UNAVAILABLE" in str(guard), guard
    q.ok(a, "ssh_exec", command="printf private-sentinel", sensitive=True)
    with sqlite3.connect(db) as conn:
        assert not conn.execute("select id from execution_history where input like '%sentinel%' or output like '%sentinel%'").fetchall()
    large = q.ok(a, "ssh_exec", command="yes testing | head -n 100000; echo END; echo DIAG >&2")
    assert large["truncated"] and "END" in large["stdout"] and "DIAG" in large["stderr"], large
    timed = q.ok(a, "ssh_exec", command="sleep 3", timeout=1)
    assert timed["state"] == "timeout" and timed["retryable"] is False
    print("sudo guard / history exclusion / long output / timeout: pass")
    src = d / "source"
    src.mkdir()
    (src / "visible").write_bytes(b"abc")
    (src / "private.log").write_bytes(b"abc")
    remote = d / "sync"
    options = dict(operation="sync", local_path=str(src), remote_path=str(remote), exclude=["*.log"])
    plan = q.ok(a, "sftp_transfer", **options, dry_run=True)
    assert not remote.exists()
    q.ok(a, "sftp_transfer", **options, plan_revision=plan["plan_revision"])
    assert not (remote / "private.log").exists()
    assert q.ok(b, "sftp_transfer", **options)["unchanged"] == 1
    print("sync with preview / exclude / checksum: pass")

    def start(command):
        return q.ok(a, "ssh_exec", command=command, working_dir=str(d), background=True)["task_id"]

    jobs = []
    def manage(task, op, **kwargs):
        return q.ok(b, "task_manage", task_id=task, operation=op, **kwargs)

    job = start("printf 'part1'; sleep 3; printf 'part2'; exit 7")
    jobs.append(job)
    q.close(a)
    q.close(b)
    b = q.start()
    assert any(v["task_id"] == job for v in q.ok(b, "task_manage", operation="list")["tasks"])
    first = manage(job, "read", max_bytes=5)
    second = manage(job, "wait", offset=first['next_offset'], timeout_ms=9000)
    assert first["data"] + second["data"] == "part1part2", (first, second)
    assert second["state"] == "failed" and second["exit_code"] == 7, second
    a = q.start()
    job = start("sleep 12; printf surprise > should-not-exist")
    jobs.append(job)
    assert manage(job, "cancel")["state"] in ("cancelling","cancelled")
    stopped = manage(job, "wait", timeout_ms=5500)
    assert stopped["state"] == "cancelled" and not (d / "should-not-exist").exists(), stopped
    for job in jobs:
        assert manage(job, "forget")["state"] == "forgotten"
    print("job survives both IDEs / offsets / failure / cancellation / cleanup: pass")
    q.close(a)
    q.close(b)


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as td:
        try:
            test(Path(td))
        finally:
            for proc in q.clients:
                if proc.poll() is None:
                    proc.kill()
                    proc.wait()
