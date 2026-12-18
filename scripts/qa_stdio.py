"""Opt-in Linux smoke test for two stdio children and a local OpenSSH sandbox.

The SSH account must see the same temporary directory as this process.
Use a disposable key and the isolated loopback configuration in QA.md.
"""

import concurrent.futures
import hashlib
import json
import os
import sqlite3
import subprocess
import sys
import tempfile
import time
from pathlib import Path

clients = []
if not __debug__:
    raise RuntimeError("Assertions must be enabled")
if os.getenv("SSHMCP_LOCAL_SSH_HOST") != "127.0.0.1" or len(sys.argv) != 2:
    raise SystemExit("Use an isolated loopback SSH host. See QA.md for setup.")
binary = Path(sys.argv[1]).resolve()
if not Path(os.environ["SSHMCP_LOCAL_SSH_KEY"]).is_absolute():
    raise SystemExit("Use an absolute test key path")


def rpc(p, method, params, i):
    p.stdin.write(
        json.dumps(
            dict(
                jsonrpc="2.0", method=method, params=params, **({"id": i} if i else {})
            )
        )
        + "\n"
    )
    p.stdin.flush()
    if not i:
        return
    while True:
        line = p.stdout.readline()
        assert line, p.stderr.read()
        r = json.loads(line)
        if r.get("id") == i:
            assert "error" not in r, r
            return r["result"]


def start():
    p = subprocess.Popen(
        [binary, "-config", str(cfg)],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        cwd=d,
    )
    clients.append(p)
    init = rpc(
        p,
        "initialize",
        {
            "protocolVersion": "2025-03-26",
            "capabilities": {},
            "clientInfo": {"name": "test", "version": "1.0"},
        },
        1,
    )
    rpc(p, "notifications/initialized", {}, None)
    p.instructions = init.get("instructions", "")
    return p


def call(p, name, **args):
    return rpc(
        p,
        "tools/call",
        {"name": name, "arguments": {"connection_id": "lab", **args}},
        2,
    )


def ok(p, name, **args):
    r = call(p, name, **args)
    assert not r.get("isError"), r
    return r.get("structuredContent") or r["content"][0]["text"]


def close(p):
    p.stdin.close()
    status = p.wait(timeout=10)
    assert status == 0, p.stderr.read()


def main():
    global cfg
    cfg = d / "config.yaml"
    db = d / "store.db"
    logs = d / "combined.jsonl"
    cfg.write_text(
        json.dumps(
            {
                "state": {"database_path": str(db)},
                "logging": {"format": "json", "output": str(logs)},
            }
        )
    )
    src = d / "source"
    src.mkdir()
    (src / "中文 空格's").mkdir()
    for i in range(30):
        (src / "中文 空格's" / str(i)).write_bytes(os.urandom(i * 256))

    def digests(root):
        return {
            x.relative_to(root): hashlib.sha256(x.read_bytes()).hexdigest()
            for x in root.rglob("*")
            if x.is_file()
        }

    with concurrent.futures.ThreadPoolExecutor(6) as pool:
        a, b = list(pool.map(lambda _: start(), range(2)))

        def register(p):
            return call(
                p,
                "connection_open",
                transport="ssh",
                host="127.0.0.1",
                port=int(os.environ["SSHMCP_LOCAL_SSH_PORT"]),
                username=os.environ["SSHMCP_LOCAL_SSH_USER"],
                description="test",
                private_key=os.environ["SSHMCP_LOCAL_SSH_KEY"],
            )

        results = list(pool.map(register, [a, b]))
        assert sum(not r.get("isError") for r in results) == 1, results
        loser = a if results[0].get("isError") else b
        ok(loser, "connection_open", transport="ssh")
        print("registration conflicts and reopen: pass")
        for operation in ["mkdir", "list", "delete"]:
            err = call(a, "sftp_manage", operation=operation, remote_path=r"\aa\aa")
            assert (
                err.get("isError")
                and json.loads(err["content"][0]["text"])["operation_executed"] is False
            ), err
        print("rejected Windows paths: pass")
        remote = d / "remote folder's"
        ok(
            a,
            "sftp_transfer",
            operation="upload",
            local_path=str(src),
            remote_path=str(remote),
        )
        ok(
            b,
            "sftp_transfer",
            operation="download",
            local_path=str(d / "out"),
            remote_path=str(remote),
        )
        assert digests(src) == digests(remote) == digests(d / "out")
        print("OpenSSH SFTP nested round trip: pass")

        def run(p):
            return ok(p, "ssh_exec", command="pwd", working_dir=str(remote))

        commands = list(pool.map(run, [a, b]))
        assert all(r["stdout"].strip() == str(remote) for r in commands), commands
        h = ok(a, "connection_history")["history"]
        assert len(h) == 2 and len({x["instance_id"] for x in h}) == 2, h
        print("quoted remote working_dir + cross-process history: pass")
        src1 = d / "one"
        src1.write_bytes(os.urandom(513000))
        src2 = d / "two"
        src2.write_bytes(os.urandom(515000))

        def upload(pair):
            p, f = pair
            return call(
                p,
                "sftp_transfer",
                operation="upload",
                local_path=str(f),
                remote_path=str(d / "race"),
            )

        res = list(pool.map(upload, [(a, src1), (b, src2)]))
        assert sum(not r.get("isError") for r in res) == 1, res
        assert (d / "race").read_bytes() in [src1.read_bytes(), src2.read_bytes()]
        ok(
            a,
            "sftp_transfer",
            operation="upload",
            local_path=str(src2),
            remote_path=str(d / "race"),
            overwrite=True,
        )
        assert (d / "race").read_bytes() == src2.read_bytes()
        print("two IDEs: no-replace and replace: pass")
        # Terminate the writer while the stage exists.
        big = d / "big"
        with big.open("wb") as f:
            f.truncate(96 * 1024 * 1024)
        task = pool.submit(
            call,
            b,
            "sftp_transfer",
            operation="upload",
            local_path=str(big),
            remote_path=str(d / "race"),
            overwrite=True,
        )
        deadline = time.monotonic() + 15
        while not task.done() and time.monotonic() < deadline:
            if any(
                0 < x.stat().st_size < big.stat().st_size
                for x in d.glob(".sshmcp-*.tmp")
            ):
                b.kill()
                break
            time.sleep(0.002)
        assert b.wait(timeout=6) == -9
        assert (d / "race").read_bytes() == src2.read_bytes()
        print("SIGKILL during SFTP overwrite: old destination intact")
        with sqlite3.connect(db) as conn:
            conn.execute(
                "CREATE TRIGGER fail_history BEFORE INSERT ON execution_history BEGIN SELECT RAISE(FAIL, 'simulated failure'); END"
            )
        v = ok(a, "ssh_exec", command="printf once")
        assert v["stdout"] == "once" and "HISTORY_NOT_SAVED" in v["history_warning"], v
        assert len(ok(a, "connection_history")["history"]) == 2
        print("history write failure visible without re-exec: pass")
        close(a)
        logrows = [json.loads(x) for x in logs.read_text().splitlines()]
        assert len({x["pid"] for x in logrows}) == 2
        print("two-process JSON log: pass")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as td:
        d = Path(td)
        try:
            main()
        finally:
            for p in clients:
                if p.poll() is None:
                    p.kill()
                    p.wait()
