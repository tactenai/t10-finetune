#!/usr/bin/env python3
"""Example agent session against the curation MCP server (`ft agent mcp`).

Shows what an agent does during data preparation and what a reviewer then sees in the
review app. The "agent reasoning" here is scripted so the demo is repeatable; a real agent
(Claude Code, Claude Desktop, your own) decides the same calls itself.

    python3 scripts/mcp-agent-demo.py [--project order-management] [--store data/curation.db] [--as support-bot]

Every write is a proposal, draft or suggestion: nothing changes until a reviewer accepts it.
"""
import argparse
import json
import subprocess
import sys

ap = argparse.ArgumentParser()
ap.add_argument("--store", default="data/curation.db")
ap.add_argument("--as", dest="name", default="support-bot")
ap.add_argument("--ft", default="bin/ft")
ap.add_argument("--project", default="", help="project to use (default: FT_PROJECT or the only project)")
args = ap.parse_args()

proc = subprocess.Popen(
    [args.ft] + (["--project", args.project] if args.project else []) + ["--store", args.store, "agent", "mcp", "--as", args.name],
    stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, bufsize=1,
)
_next = 0


def rpc(method, params=None, notify=False):
    global _next
    msg = {"jsonrpc": "2.0", "method": method, "params": params or {}}
    if not notify:
        _next += 1
        msg["id"] = _next
    proc.stdin.write(json.dumps(msg) + "\n")
    proc.stdin.flush()
    if notify:
        return None
    while True:
        resp = json.loads(proc.stdout.readline())
        if resp.get("id") == _next:
            if "error" in resp:
                raise RuntimeError(resp["error"])
            return resp["result"]


def call(tool, **arguments):
    print(f"\n\033[1;35m→ {tool}\033[0m {json.dumps(arguments, ensure_ascii=False)[:300]}")
    res = rpc("tools/call", {"name": tool, "arguments": arguments})
    out = res.get("structuredContent")
    if out is None:
        out = json.loads(res["content"][0]["text"]) if res.get("content") else {}
    if res.get("isError"):
        print("  \033[31merror:\033[0m", res["content"][0]["text"])
        return None
    text = json.dumps(out, ensure_ascii=False)
    print("  \033[2m← " + (text[:400] + "…" if len(text) > 400 else text) + "\033[0m")
    return out


def say(s):
    print(f"\n\033[1;36m# {s}\033[0m")


rpc("initialize", {"protocolVersion": "2025-06-18", "capabilities": {},
                   "clientInfo": {"name": "demo-agent", "version": "0"}})
rpc("notifications/initialized", notify=True)
tools = rpc("tools/list")["tools"]
say("Connected. Tools: " + ", ".join(t["name"] for t in tools))


def find(records, text):
    return next((r for r in records if text.lower() in r["question"].lower()), None)


# 1. Fix records the automatic checks held back.
say("Step 1: look at drafts the quality checks flagged")
drafts = call("list_records", state="draft")["records"]
short = find(drafts, "express shipping")
if short:
    rec = call("get_record", id=short["id"])
    say(f"'{short['question']}' was flagged {short['flags']}: rewrite the answer")
    msgs = rec["record"]["messages"]
    msgs[-1]["content"] = ("Express shipping costs $12.95 and arrives in 1–2 business days if you "
                           "order before 2 pm. It's free on orders over $150. You'll see the "
                           "delivery date at checkout before you pay.")
    call("propose_edit", record_id=short["id"], base_revision=rec["record"]["revision_id"],
         messages=msgs, explanation="The answer was a bare 'Yes.'; gave the price, speed and free threshold.")

# 2. Fix a low-scoring record in the review queue.
say("Step 2: find low-scoring records waiting for review")
queue = call("list_records", state="needs_review", category="returns")["records"]
weak = sorted([r for r in queue if r.get("score")], key=lambda r: r["score"])[:1]
for r in weak:
    rec = call("get_record", id=r["id"])
    say(f"'{r['question']}' scored {r['score']}: {rec.get('judge_rationale', '')}")
    msgs = rec["record"]["messages"]
    msgs[-1]["content"] = ("Gift cards can't be returned or exchanged for cash. If a gift card was "
                           "charged but never arrived, report it from Orders > Report a problem and "
                           "we'll reissue it.")
    call("propose_edit", record_id=r["id"], base_revision=rec["record"]["revision_id"],
         messages=msgs, explanation="Replaced a bare refusal with the actual policy and a next step.")

# 3. Add coverage: a new draft derived from an approved record.
say("Step 3: add a new training example where coverage is thin")
approved = call("list_records", state="approved")["records"]
parent = find(approved, "ship to Canada")
draft = call("create_draft", category="shipping", parent_ids=[parent["id"]] if parent else [], messages=[
    {"role": "user", "content": "Do you ship to the UK, and will I pay import fees?"},
    {"role": "assistant", "content": "Yes. We ship to the UK with tracked delivery in 4–7 business days. "
     "VAT and duties are included in the price at checkout, so there's nothing extra to pay on delivery."},
])

# 4. Turn a repeated correction into a guideline suggestion.
say("Step 4: suggest a reviewer guideline from what it fixed")
call("suggest_guideline",
     addition="Never approve a bare refusal or one-word answer: state the policy and give the customer a next step.",
     evidence="Fixed 'Can I return a gift card?' (refusal) and 'How much is express shipping?' ('Yes.').")

# 5. Check what is waiting for the reviewer.
say("Step 5: what is now waiting for a human")
pending = call("list_proposals", status="pending")["proposals"]
print(f"\n{len(pending)} pending proposals. Open http://127.0.0.1:8377 to accept or reject them.")
proc.stdin.close()
proc.wait()
