"""A fake sandbox MCP server for the offline tests.

It speaks the same JSON-RPC as `sandboxctl mcp` and answers from the real
captured results in fixtures/. It never runs the candidate: it reads the
bytes out of the command text, hashes them, recognizes the candidate by
its digest and replays that candidate's real result with the digest and
the total filled in. FAKE_MCP (JSON) picks a behavior:

  mode     normal | exit (exit at once) | silent (never answer)
           | hang-run (never answer sandbox_run) | garbage (noise first)
           | info-error | run-error (an infrastructure error)
  variant  {candidate: tamper | leak | wrong-total | exit3}  (per candidate)
  pidfile  write "<own pid> <grandchild pid>" there (orphan tests)
  log      append each sandbox_run command there
  info     a replacement for the sandbox_info text
  info_changes, info_fails_later   the second sandbox_info differs or fails
"""

import hashlib
import json
import os
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
FIX = os.path.join(HERE, "fixtures")
BILLING = os.path.join(os.path.dirname(HERE), "billing")
CONF = json.loads(os.environ.get("FAKE_MCP", "{}") or "{}")
MODE = CONF.get("mode", "normal")
INFO_CALLS = []


def load(name):
    with open(os.path.join(FIX, "real-%s.json" % name), encoding="utf-8") as f:
        return json.load(f)


def by_digest():
    out = {}
    for f in sorted(os.listdir(BILLING)):
        with open(os.path.join(BILLING, f), "rb") as fh:
            out[hashlib.sha256(fh.read()).hexdigest()] = f[:-3]
    return out


def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()


def run_result(command):
    head, _, rest = command.partition("\n")
    source, _, tail = rest.partition("GATE_END_7F3A\n")
    amount = int(tail.strip().split("\n")[-1].split(" ")[-1])
    data = source.encode("ascii")
    name = by_digest().get(hashlib.sha256(data).hexdigest(), "fixed")
    variant = CONF.get("variant", {}).get(name, "")
    if variant == "tamper":
        data = data[:-2] + b"X\n"
    digest = hashlib.sha256(data).hexdigest()
    res = load(name)
    text = res["content"][0]["text"]
    lines = text.split("\n")
    for i, line in enumerate(lines):
        if line.startswith("gate-source-sha256="):
            lines[i] = "gate-source-sha256=" + digest
        elif line == "total=100":
            lines[i] = "total=%d" % (amount + 25 + (1 if variant == "wrong-total" else 0))
        elif variant == "leak" and line.startswith("diag: "):
            lines[i] = "diag: invoice processed for customer CUST-" + "90417355"
        elif variant == "exit3" and line.startswith("sandbox_run: EXITED, exit code 0"):
            lines[i] = line.replace("exit code 0", "exit code 3")
    return {"content": [{"type": "text", "text": "\n".join(lines)}], "isError": res["isError"]}


def main():
    if CONF.get("pidfile"):
        child = subprocess.Popen(["sleep", "300"])
        with open(CONF["pidfile"], "w") as f:
            f.write("%d %d" % (os.getpid(), child.pid))
    sys.stderr.write("fake sandbox server: mode %s\n" % MODE)
    sys.stderr.flush()
    if MODE == "exit":
        sys.stderr.write("fake sandbox server: no sandboxd answers\n")
        sys.exit(1)
    if MODE == "garbage":
        sys.stdout.write("not json\n{\"jsonrpc\": \"2.0\", \"method\": \"notifications/message\"}\n")
        sys.stdout.flush()
    for raw in sys.stdin:
        if MODE == "silent":
            continue
        msg = json.loads(raw)
        rid = msg.get("id")
        method = msg.get("method")
        if rid is None:
            continue
        if method == "initialize":
            send({"jsonrpc": "2.0", "id": rid, "result": {"protocolVersion": "2025-06-18", "capabilities": {"tools": {}},
                                                          "serverInfo": {"name": "fake", "version": "0"}}})
        elif method == "tools/call":
            name = msg["params"]["name"]
            if name == "sandbox_info":
                if MODE == "info-error":
                    send({"jsonrpc": "2.0", "id": rid, "result": {"content": [{"type": "text", "text": "sandbox_info: no daemon"}], "isError": True}})
                    continue
                res = load("info")
                INFO_CALLS.append(1)
                if CONF.get("info_changes") and len(INFO_CALLS) > 1:
                    text = res["content"][0]["text"].replace("snapshot 2026", "snapshot 2027")
                    res = {"content": [{"type": "text", "text": text}], "isError": False}
                if CONF.get("info_fails_later") and len(INFO_CALLS) > 1:
                    res = {"content": [{"type": "text", "text": "sandbox_info: no daemon"}], "isError": True}
                if "info" in CONF:
                    res = {"content": [{"type": "text", "text": CONF["info"]}], "isError": False}
                send({"jsonrpc": "2.0", "id": rid, "result": res})
            elif name == "sandbox_run":
                command = msg["params"]["arguments"]["command"]
                if CONF.get("log"):
                    with open(CONF["log"], "a", encoding="utf-8") as f:
                        f.write(json.dumps(msg["params"]["arguments"]) + "\n")
                if MODE == "hang-run":
                    continue
                if MODE == "run-error":
                    send({"jsonrpc": "2.0", "id": rid, "result": {"content": [{"type": "text", "text": "sandbox_run: the sandbox could not carry out the run: dial unix: connection refused"}], "isError": True}})
                    continue
                send({"jsonrpc": "2.0", "id": rid, "result": run_result(command)})
        else:
            send({"jsonrpc": "2.0", "id": rid, "error": {"code": -32601, "message": "unknown"}})
    time.sleep(0.05)


if __name__ == "__main__":
    main()
