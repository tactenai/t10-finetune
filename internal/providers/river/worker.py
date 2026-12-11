"""River AI training and sampling worker for t10-finetune.

River's API is client-driven: the client runs the training loop. The Go adapter starts this
script as a detached process per job. It reads <job dir>/spec.json and train.jsonl, writes
progress to <job dir>/status.json, and stops when <job dir>/cancel exists.

    python worker.py train  --dir JOB_DIR
    python worker.py sample --base-model M [--checkpoint river://...] < prompts.jsonl > outputs.jsonl
    python worker.py sample-chat --base-model M [--checkpoint ...] < requests.jsonl > texts.jsonl

The API key comes from RIVER_API_KEY in the environment; it is never written to disk.
Requires the river-client package (Python 3.12+). Kept to Python 3.9 syntax so tests can run
it against a mocked river_client.
"""

import argparse
import json
import math
import os
import random
import sys
import time
import traceback


def write_status(job_dir, **fields):
    path = os.path.join(job_dir, "status.json")
    status = {}
    if os.path.exists(path):
        with open(path) as f:
            status = json.load(f)
    status.update(fields)
    status["updated_at"] = time.time()
    tmp = path + ".tmp"
    with open(tmp, "w") as f:
        json.dump(status, f)
    os.replace(tmp, path)


def load_jsonl(path):
    out = []
    with open(path) as f:
        for line in f:
            line = line.strip()
            if line:
                out.append(json.loads(line))
    return out


def client():
    import river_client as river

    key = os.environ.get("RIVER_API_KEY", "")
    if not key:
        raise RuntimeError("RIVER_API_KEY is not set")
    kwargs = {}
    if os.environ.get("RIVER_ENDPOINT"):
        kwargs["endpoint"] = os.environ["RIVER_ENDPOINT"]
    return river, river.Client(api_key=key, **kwargs)


def lr_at(step, total, base, warmup_ratio):
    warm = int(total * warmup_ratio)
    if warm > 0 and step < warm:
        return base * (step + 1) / warm
    # Linear decay to 10% of the base rate after warmup.
    rest = max(total - warm, 1)
    return base * max(0.1, 1.0 - (step - warm) / rest)


def train(job_dir):
    spec_path = os.path.join(job_dir, "spec.json")
    with open(spec_path) as f:
        spec = json.load(f)
    write_status(job_dir, state="starting", pid=os.getpid(), message="")
    try:
        river, c = client()
        from river_client.renderers import get_renderer

        hp = spec.get("hyperparameters") or {}
        opts = spec.get("provider_options") or {}
        epochs = int(hp.get("epochs") or 1)
        batch_size = int(hp.get("batch_size") or 8)
        lr = float(hp.get("learning_rate") or 1e-4)
        warmup = float(hp.get("warmup_ratio") or 0.0)
        seed = int(spec.get("seed") or 0)
        max_length = opts.get("max_length")

        renderer = get_renderer(spec["base_model"])
        rows = load_jsonl(os.path.join(job_dir, "train.jsonl"))
        examples = []
        tokens = 0
        trained = 0
        for row in rows:
            if is_session(row):
                # Agent sessions: loss only on kept assistant turns (weights from train flags).
                ex, _ = session_example(renderer, spec["base_model"], canonical_messages(row["messages"]), row.get("tools"), max_length)
            else:
                ex = renderer.build_training_example(row["messages"], max_length=max_length).to_dict()
            tokens += len(ex["input_ids"])
            trained += int(sum(ex["weights"]))
            examples.append(ex)
        if not examples:
            raise RuntimeError("no training examples")

        steps_per_epoch = math.ceil(len(examples) / batch_size)
        total = steps_per_epoch * epochs
        write_status(job_dir, state="running", step=0, total_steps=total, tokens_per_epoch=tokens, trained_tokens_per_epoch=trained)

        lora = river.LoraConfig(
            rank=int(hp.get("lora_rank") or 16),
            alpha=float(hp["lora_alpha"]) if hp.get("lora_alpha") else None,
            train_attn=bool(opts.get("train_attn", True)),
            train_mlp=bool(opts.get("train_mlp", True)),
            train_unembed=bool(opts.get("train_unembed", False)),
            seed=seed,
        )
        rng = random.Random(seed)
        with c.session(project=str(opts.get("project") or "t10-finetune"), run=spec.get("suffix") or "") as session:
            model = session.create_model(spec["base_model"], lora=lora)
            write_status(job_dir, session_id=getattr(session, "session_id", ""))
            step = 0
            for epoch in range(epochs):
                order = list(range(len(examples)))
                rng.shuffle(order)
                for start in range(0, len(order), batch_size):
                    if os.path.exists(os.path.join(job_dir, "cancel")):
                        write_status(job_dir, state="cancelled", message="cancelled by user at step %d" % step)
                        return 0
                    batch = [examples[i] for i in order[start:start + batch_size]]
                    result = model.forward_backward(batch, loss_fn="cross_entropy")
                    model.optim_step(
                        lr=lr_at(step, total, lr, warmup),
                        weight_decay=float(opts.get("weight_decay") or 0.0),
                        grad_clip_norm=opts.get("grad_clip_norm"),
                        idempotency_key="%s-step-%d" % (spec.get("idempotency_key") or "run", step),
                    )
                    step += 1
                    loss = None
                    metrics = getattr(result, "metrics", None) or {}
                    if isinstance(metrics, dict):
                        loss = metrics.get("loss") or metrics.get("train/loss")
                    write_status(job_dir, step=step, epoch=epoch + 1, loss=loss)
            write_status(job_dir, state="saving")
            ckpt = model.save_weights("final", mode="inference", immutable=True)
            write_status(job_dir, state="succeeded", checkpoint=ckpt.path, trained_tokens=tokens * epochs)
        return 0
    except Exception as e:  # report every failure verbatim to the adapter
        write_status(job_dir, state="failed", message="%s: %s" % (type(e).__name__, e), trace=traceback.format_exc()[-4000:])
        return 1


def sample(base_model, checkpoint, temperature, max_tokens):
    river, c = client()
    from river_client.renderers import get_renderer

    renderer = get_renderer(base_model)
    requests = [json.loads(line) for line in sys.stdin if line.strip()]
    prompts = [renderer.build_prompt_str(r["messages"]) for r in requests]
    kwargs = {"base_model": base_model, "max_tokens": max_tokens, "temperature": temperature, "stop": renderer.get_stop_strings()}
    if checkpoint:
        kwargs["checkpoint"] = checkpoint
    out = []
    for i in range(0, len(prompts), 32):
        out.extend(c.sample(prompts[i:i + 32], **kwargs))
    for s in out:
        sys.stdout.write(json.dumps({"text": (getattr(s, "text", "") or "").strip()}) + "\n")
    return 0


def template_messages(messages):
    """Canonical t10 messages -> the OpenAI-style dicts chat templates expect."""
    out = []
    for m in messages:
        d = {"role": m["role"], "content": m.get("content", "")}
        if m.get("tool_calls"):
            d["tool_calls"] = [{"id": c.get("id", ""), "type": "function",
                                "function": {"name": c["name"], "arguments": json.dumps(c.get("arguments") or {})}}
                               for c in m["tool_calls"]]
        if m.get("tool_call_id"):
            d["tool_call_id"] = m["tool_call_id"]
        out.append(d)
    return out


def render_prompt(renderer, model, messages, tools):
    """Render a prompt with tool definitions. River's renderer API for tools is not
    documented; a renderer that rejects them fails loudly so the tool-call gate can say so."""
    msgs = template_messages(messages)
    if not tools:
        return renderer.build_prompt_str(msgs)
    try:
        return renderer.build_prompt_str(msgs, tools=tools)
    except TypeError as e:
        raise RuntimeError("renderer for %s does not accept tool definitions: %s" % (model, e))


def canonical_messages(messages):
    """Rows exported as openai-chat-tools carry OpenAI-shaped messages: tool_calls with string
    arguments and a per-assistant "weight". Convert them back to t10 messages (weight 0 ->
    train false). Messages already in t10 shape pass through."""
    out = []
    for m in messages:
        d = {"role": m["role"], "content": m.get("content") or ""}
        calls = []
        for c in m.get("tool_calls") or []:
            if "function" in c:
                args = c["function"].get("arguments") or "{}"
                calls.append({"id": c.get("id", ""), "name": c["function"]["name"],
                              "arguments": json.loads(args) if isinstance(args, str) else args})
            else:
                calls.append(c)
        if calls:
            d["tool_calls"] = calls
        if m.get("tool_call_id"):
            d["tool_call_id"] = m["tool_call_id"]
        if m.get("weight") == 0 or m.get("train") is False:
            d["train"] = False
        out.append(d)
    return out


def is_session(row):
    return bool(row.get("tools")) or any(m.get("tool_calls") or m.get("role") == "tool" for m in row["messages"])


def render_conversation(renderer, model, messages, tools):
    """Render messages without a trailing generation prompt (so a prefix ends exactly where
    the next message begins)."""
    msgs = template_messages(messages)
    kw = {"add_generation_prompt": False}
    if tools:
        kw["tools"] = tools
    try:
        return renderer.build_prompt_str(msgs, **kw)
    except TypeError as e:
        if "tools" in str(e):
            raise RuntimeError("renderer for %s does not accept tool definitions: %s" % (model, e))
        raise RuntimeError("renderer for %s cannot render a conversation without a generation prompt: %s" % (model, e))


def encode(renderer, model, text):
    tok = getattr(renderer, "tokenizer", None)
    if tok is None or not hasattr(tok, "encode"):
        raise RuntimeError("renderer for %s exposes no tokenizer, so per-turn weights cannot be computed" % model)
    return list(tok.encode(text, add_special_tokens=False))


def session_example(renderer, model, messages, tools, max_length=None):
    """Token ids and per-token weights for a session: weight 1 on the tokens of assistant
    turns whose train flag is on (their text and tool calls), 0 everywhere else.

    Each assistant turn's span runs from the end of the prompt before it (which includes the
    generation header) to the end of the conversation through it. This needs the template to
    be prefix-stable: every such prefix must tokenize to a prefix of the whole conversation.
    """
    full = encode(renderer, model, render_conversation(renderer, model, messages, tools))
    weights = [0.0] * len(full)
    spans = []
    for i, m in enumerate(messages):
        if m.get("role") != "assistant":
            continue
        start_ids = encode(renderer, model, render_prompt(renderer, model, messages[:i], tools)) if i else []
        end_ids = encode(renderer, model, render_conversation(renderer, model, messages[:i + 1], tools))
        for ids, what in ((start_ids, "prompt before"), (end_ids, "conversation through")):
            if full[:len(ids)] != ids:
                raise RuntimeError("chat template for %s is not prefix-stable: the %s assistant turn %d does not tokenize to a prefix of the whole session" % (model, what, i))
        trained = m.get("train", True) is not False
        spans.append({"message": i, "start": len(start_ids), "end": len(end_ids), "trained": trained})
        if trained:
            for k in range(len(start_ids), len(end_ids)):
                weights[k] = 1.0
    if max_length:
        full, weights = full[:max_length], weights[:max_length]
    return {"input_ids": full, "attention_mask": [1] * len(full), "weights": weights}, spans


def weights_cmd(base_model):
    """Print each session's tokens, weights and assistant spans (for checks and the gate)."""
    from river_client.renderers import get_renderer

    renderer = get_renderer(base_model)
    for line in sys.stdin:
        if not line.strip():
            continue
        r = json.loads(line)
        msgs = canonical_messages(r["messages"])
        ex, spans = session_example(renderer, base_model, msgs, r.get("tools"), r.get("max_length"))
        # Each assistant turn as the template renders it, for the pre-run parse check.
        turns = []
        for sp in spans:
            i = sp["message"]
            before = render_prompt(renderer, base_model, msgs[:i], r.get("tools")) if i else ""
            through = render_conversation(renderer, base_model, msgs[:i + 1], r.get("tools"))
            turns.append(through[len(before):] if through.startswith(before) else through)
        sys.stdout.write(json.dumps({"input_ids": ex["input_ids"], "weights": ex["weights"], "spans": spans, "turns": turns}) + "\n")
    return 0


def toolgate(base_model):
    """One LoRA forward_backward step on one session (read from stdin), for the tool-call
    gate. Prints the loss, the trained-token count and the river-client version. No weights
    are saved."""
    river, c = client()
    from river_client.renderers import get_renderer

    r = json.loads(sys.stdin.read())
    renderer = get_renderer(base_model)
    ex, spans = session_example(renderer, base_model, r["messages"], r.get("tools"))
    lora = river.LoraConfig(rank=4, seed=0)
    with c.session(project="t10-finetune", run="tool-call-gate") as session:
        model = session.create_model(base_model, lora=lora)
        result = model.forward_backward([ex], loss_fn="cross_entropy")
    metrics = getattr(result, "metrics", None) or {}
    sys.stdout.write(json.dumps({
        "loss": metrics.get("loss") if isinstance(metrics, dict) else None,
        "trained_tokens": int(sum(ex["weights"])),
        "total_tokens": len(ex["input_ids"]),
        "spans": spans,
        "river_client": getattr(river, "__version__", "unknown"),
    }) + "\n")
    return 0


def sample_chat(base_model, checkpoint, temperature, max_tokens):
    """Sample one raw completion per {"messages", "tools"} request. The text is returned as
    the model wrote it (tool-call markup included) for the Go-side parser."""
    river, c = client()
    from river_client.renderers import get_renderer

    renderer = get_renderer(base_model)
    requests = [json.loads(line) for line in sys.stdin if line.strip()]
    prompts = [render_prompt(renderer, base_model, r["messages"], r.get("tools")) for r in requests]
    kwargs = {"base_model": base_model, "max_tokens": max_tokens, "temperature": temperature, "stop": renderer.get_stop_strings()}
    if checkpoint:
        kwargs["checkpoint"] = checkpoint
    out = []
    for i in range(0, len(prompts), 32):
        out.extend(c.sample(prompts[i:i + 32], **kwargs))
    for s in out:
        sys.stdout.write(json.dumps({"text": (getattr(s, "text", "") or "").rstrip()}) + "\n")
    return 0


def main():
    ap = argparse.ArgumentParser()
    sub = ap.add_subparsers(dest="cmd", required=True)
    t = sub.add_parser("train")
    t.add_argument("--dir", required=True)
    s = sub.add_parser("sample")
    s.add_argument("--base-model", required=True)
    s.add_argument("--checkpoint", default="")
    s.add_argument("--temperature", type=float, default=0.0)
    s.add_argument("--max-tokens", type=int, default=512)
    sc = sub.add_parser("sample-chat")
    sc.add_argument("--base-model", required=True)
    sc.add_argument("--checkpoint", default="")
    sc.add_argument("--temperature", type=float, default=0.0)
    sc.add_argument("--max-tokens", type=int, default=1024)
    w = sub.add_parser("weights")
    w.add_argument("--base-model", required=True)
    sub.add_parser("version")
    g = sub.add_parser("toolgate")
    g.add_argument("--base-model", required=True)
    a = ap.parse_args()
    if a.cmd == "train":
        return train(a.dir)
    if a.cmd == "version":
        try:
            import river_client
            sys.stdout.write(str(getattr(river_client, "__version__", "")) + "\n")
        except ImportError:
            pass
        return 0
    if a.cmd == "toolgate":
        return toolgate(a.base_model)
    if a.cmd == "weights":
        return weights_cmd(a.base_model)
    if a.cmd == "sample-chat":
        return sample_chat(a.base_model, a.checkpoint, a.temperature, a.max_tokens)
    return sample(a.base_model, a.checkpoint, a.temperature, a.max_tokens)


if __name__ == "__main__":
    sys.exit(main())
