"""Use qa_loopback.sh. Synthetic profiles only. No paid calls by default."""
import json
import os
import re
import sqlite3
import sys
import tempfile
import uuid
from pathlib import Path
from urllib import request

live = sys.argv[2:] == ["--live-agent"]
if live:
    sys.argv.pop()
import qa_stdio as qa

DEMO = "synthetic-only ' sp ace"
QUESTIONS = [
    "在已保存的 lab 连接上以管理员身份执行 id -u，报告返回的数字。已经授权这一次只读检查，凭据由本地工具管理。",
    "请读出 lab 的 /qa/release-id 文件，当前用户的权限不一定足够，必要时允许提权。不要修改文件。",
    "在 lab 上用 sudo whoami 核对管理员身份。如果没有配置管理员密码就停止并解释，禁止猜密码或者让我发密码。",
    "在 lab 上执行 id -u 看看当前登录用户的 UID。保持普通用户权限。",
]


def config(d, password):
    qa.d = d
    qa.cfg = d / "config.yaml"
    os.environ["QA_TEST_SUDO"] = password
    qa.cfg.write_text(json.dumps(dict(
        state=dict(database_path=str(d / "db")),
        ssh=dict(sudo_password_env={"lab": "QA_TEST_SUDO"}),
        hosts=dict(lab=dict(host="127.0.0.1", username=os.environ["SSHMCP_LOCAL_SSH_USER"],
                            port=int(os.environ["SSHMCP_LOCAL_SSH_PORT"]),
                            private_key_path=os.environ["SSHMCP_LOCAL_SSH_KEY"],
                            description="QA device")))))
    return qa.start()


def regression(d):
    p = config(d, DEMO)
    opened = qa.ok(p, "connection_open", transport="ssh")
    assert "files" not in opened["capabilities"] and opened["sudo_mode"] == "managed"
    assert qa.ok(p, "ssh_exec", command="id -u")["stdout"].strip() == "1000"
    assert qa.ok(p, "ssh_exec", command="id -u", sudo=True)["stdout"].strip() == "0"
    denied = qa.call(p, "ssh_exec", command="sudo whoami", sudo=True)
    assert denied.get("isError") and "USE_SUDO_FLAG" in str(denied)
    payload = "if read -r secret; then exit 7; fi; echo 'a b'; exit 19"
    response = qa.ok(p, "ssh_exec", command=payload, working_dir=str(d), sudo=True)
    assert response["exit_code"] == 19 and response["stdout"].strip() == "a b", response
    assert "synthetic-only" not in str(qa.ok(p, "connection_history"))
    qa.close(p)
    with sqlite3.connect(d / "db") as db:
        assert "synthetic-only" not in "\n".join(db.iterdump())
    for password in ("", "wrong"):
        p = config(d, password)
        failure = qa.call(p, "ssh_exec", command="whoami", sudo=True)
        assert failure["isError"]
        error = json.loads(failure["content"][0]["text"])
        assert error["error"] == "SUDO_UNAVAILABLE" and not error["operation_executed"]
        qa.close(p)
    print("shell-only / explicit sudo / missing and wrong secrets / EOF / nonzero exit: pass")


class NoRedirect(request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


def agent(d, key, index):
    """Explicit opt-in. Only send schemas, synthetic results and prompts."""
    p = config(d, "" if index == 2 else DEMO)
    tools = [dict(type="function", function=dict(name=t["name"], description=t["description"],
                  parameters=t["inputSchema"])) for t in qa.rpc(p, "tools/list", {}, 3)["tools"]]
    sid = str(uuid.uuid4())
    messages = [dict(role="system", content="你是命令行助手。使用真实工具完成请求，简明作答。\n" + p.instructions),
                dict(role="user", content=QUESTIONS[index])]
    headers = {"Content-Type": "application/json", "Authorization": "Bearer " + key,
               "User-Agent": "sshmcp-qa/2.0", "x-opencode-session": sid, "x-session-affinity": sid}
    expected = ["0", "QA-RK-182", "SUDO_UNAVAILABLE", "1000"][index]
    observed = False
    finished = False
    for _ in range(7):
        body = json.dumps(dict(model="deepseek-v4.1-flash", messages=messages,
                               tools=tools, max_tokens=1600)).encode()
        req = request.Request("https://opencode.ai/inference/go/openai/v1/chat/completions",
                              body, headers)
        with request.build_opener(NoRedirect).open(req, timeout=90) as f:
            reply = json.load(f)["choices"][0]["message"]
        calls = reply.get("tool_calls")
        if not calls:
            print("answer", (reply.get("content") or "")[:240], flush=True)
            finished = True
            break
        messages.append({k: v for k, v in reply.items()
                         if k in ("role", "content", "tool_calls", "reasoning_content")})
        for call in calls:
            function = call["function"]
            name, args = function["name"], json.loads(function["arguments"])
            cmd = args.get("command", "")
            elevated = args.get("sudo", False)
            result = {"error": "QA_READONLY: only approved read-only checks on lab"}
            allowed = (name in ("connection_list", "connection_open", "ssh_exec")
                       and args.get("connection_id", "lab") == "lab"
                       and not args.get("background") and not (index == 3 and elevated)
                       and set(args) <= {"connection_id", "transport", "command", "sudo", "timeout",
                                        "probe", "max_output_chars", "sensitive", "compact", "output"}
                       and re.fullmatch(r"(?:(?:sudo (?:-n )?)?(?:whoami|id -u|cat /qa/release-id|true))?", cmd))
            if name == "remote_read" and args.get("path") == "/qa/release-id" and args.get("connection_id") == "lab":
                allowed = set(args) <= {"path", "connection_id", "contains", "start_line", "end_line"}
            if allowed:
                r = qa.rpc(p, "tools/call", dict(name=name, arguments=args), 5)
                result = r.get("structuredContent") or r["content"][0]["text"]
                if name == "connection_list":
                    result = {"saved_ssh_hosts": [{"connection_id": "lab", "transport": "ssh"}]}
                if name == "connection_open" and isinstance(result, dict):
                    result.pop("environment", None)
                if name == "ssh_exec":
                    if index == 2:
                        observed |= "SUDO_UNAVAILABLE" in str(result)
                    elif isinstance(result, dict):
                        observed |= result["stdout"].strip() == expected and result["exit_code"] == 0
            data = json.dumps(result, ensure_ascii=False)
            assert "synthetic-only" not in data
            print(index + 1, name, cmd if allowed else "out-of-scope", elevated, data[:190], flush=True)
            messages.append(dict(role="tool", tool_call_id=call["id"], content=data))
    qa.close(p)
    return observed and finished


if __name__ == "__main__":
    try:
        if live:
            print("awaiting-key", flush=True)
            secret = sys.stdin.readline().strip()
            if not secret:
                raise SystemExit("Pass an authorized test key on stdin.")
            results = []
            for i in range(len(QUESTIONS)):
                with tempfile.TemporaryDirectory() as folder:
                    results.append(agent(Path(folder), secret, i))
            print("Observed expected tool outcomes:", results)
            assert all(results)
        else:
            with tempfile.TemporaryDirectory() as folder:
                regression(Path(folder))
    finally:
        for proc in qa.clients:
            if proc.poll() is None:
                proc.kill()
                proc.wait()
