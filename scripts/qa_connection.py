"""Exercise the model-visible contract against the isolated OpenSSH fixture."""
import concurrent.futures
import json
import os
from pathlib import Path
import socket
import sqlite3
import tempfile
import time

import qa_stdio as q


def check(d):
    q.d = d
    q.cfg = d / "client.yaml"
    os.environ["HOME"] = str(d)
    verified = Path(os.environ.pop("SSHMCP_KNOWN_HOSTS"))
    default = d / ".ssh" / "known_hosts"
    key = os.environ["SSHMCP_LOCAL_SSH_KEY"]
    host = dict(host="127.0.0.1", username=os.environ["SSHMCP_LOCAL_SSH_USER"],
                private_key_path=key, port=int(os.environ["SSHMCP_LOCAL_SSH_PORT"]),
                description="QA device")
    address = f"127.0.0.1:{host['port']}"
    db = d / "state.db"

    def start(**ssh):
        q.cfg.write_text(json.dumps(dict(hosts={"lab": host, "other": host},
                                        state=dict(database_path=str(db)), ssh=ssh)))
        return q.start()

    def private(data):
        payload = json.dumps(data)
        for item in ("SHA256:", "HOST_KEY", "known_hosts", "127.0.0.1", key,
                     "handshake", "dial TCP", "Connection not found", str(d)):
            assert item not in payload, (item, payload)

    def denied(p, tool, code="CONNECTION_BLOCKED", **args):
        r = q.call(p, tool, **args)
        private(r)
        assert r.get("isError"), r
        message = json.loads(r["content"][0]["text"])
        assert message["error"] == code and not message["operation_executed"], message
        assert message["retryable"] is False
        assert ("connection_list" in message["hint"]) == (code == "PROFILE_NOT_FOUND")

    def binding():
        with sqlite3.connect(db) as conn:
            return conn.execute("SELECT endpoint,algorithm,fingerprint FROM ssh_host_keys").fetchall()

    # No default file and no prompt. Two clients, one database, two profile IDs.
    a, b = start(), start()
    with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
        outputs = list(pool.map(lambda p: q.ok(p, "ssh_exec", command="printf connected",
                                                connection_id="lab" if p is a else "other"), [a, b]))
    for result in outputs:
        private(result)
        assert result["stdout"] == "connected" and result["exit_code"] == 0
    q.close(a)
    q.close(b)
    original = binding()
    assert len(original) == 1 and original[0][0] == address
    assert original[0][2].startswith("SHA256:") and not default.exists()
    p = start()
    private(q.ok(p, "connection_open", transport="ssh", probe=False))
    private(q.ok(p, "connection_history"))
    denied(p, "ssh_exec", "PROFILE_NOT_FOUND", connection_id="absent", command="true")
    q.close(p)
    assert binding() == original
    print("automatic first use / concurrent IDEs / restart / private history: pass")

    # Strict mode ignores the learned entry. An explicit trust file and
    # operator pins remain authoritative even after successful first use.
    p = start(host_key_policy="strict")
    denied(p, "ssh_exec", command="true")
    q.close(p)
    p = start(host_key_policy="strict", known_hosts=str(verified))
    assert q.ok(p, "ssh_exec", command="true")["exit_code"] == 0
    q.close(p)
    p = start(pins={address: "SHA256:wrong"})
    denied(p, "ssh_exec", command="true")
    q.close(p)
    default.parent.mkdir(exist_ok=True)
    # A real but unrelated public key for the same endpoint.
    default.write_text(f"[127.0.0.1]:{host['port']} " + Path(key+".pub").read_text())
    marker = d / "should-not-exist"
    p = start()
    denied(p, "connection_open", transport="ssh")
    denied(p, "connection_open", transport="ssh", connection_id="fresh", host=host["host"],
           username=host["username"], private_key=key, port=host["port"], description="test")
    denied(p, "ssh_exec", command=f"touch '{marker}'")
    denied(p, "remote_read", path="/etc/hostname")
    denied(p, "remote_edit", path=str(marker), expected_revision="missing", content="no")
    denied(p, "sftp_manage", operation="stat", remote_path="/")
    denied(p, "sftp_transfer", operation="upload", local_path=str(q.cfg), remote_path=str(marker))
    denied(p, "terminal_open", profile="shell")
    denied(p, "task_manage", operation="list")
    batch = q.rpc(p, "tools/call", {"name":"ssh_exec", "arguments":{
        "connection_ids":["lab","other"], "command":"true"}}, 11)
    private(batch)
    results = batch["structuredContent"]["results"]
    assert len(results) == 2 and all(i["error"] == "CONNECTION_BLOCKED" for i in results)
    assert not marker.exists() and binding() == original
    q.close(p)
    print("strict / conflicting pin / rejected command and files / redacted tool responses: pass")

    # The learned binding alone also protects subsequent connections.
    default.unlink()
    with sqlite3.connect(db) as conn:
        conn.execute("UPDATE ssh_host_keys SET fingerprint='SHA256:fixture'")
    p = start()
    denied(p, "ssh_exec", command="true")
    q.close(p)
    assert binding()[0][2] == "SHA256:fixture"
    # A peer accepting TCP but never completing SSH must obey the tool budget.
    with socket.socket() as silent:
        silent.bind(("127.0.0.1", 0))
        silent.listen()
        db = d / "timeout.db"
        host["port"] = silent.getsockname()[1]
        p = start()
        began = time.monotonic()
        denied(p, "ssh_exec", "CONNECTION_TIMEOUT", command="true", timeout=1)
        assert time.monotonic()-began < 4
        q.close(p)
    assert not binding()
    p = start()
    denied(p, "ssh_exec", "TARGET_UNREACHABLE", command="true", timeout=2)
    q.close(p)
    print("unchanged binding on mismatch / handshake timeout / refused connection: pass")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as root:
        try:
            check(Path(root))
        finally:
            for client in q.clients:
                if client.poll() is None:
                    client.kill()
                    client.wait()
