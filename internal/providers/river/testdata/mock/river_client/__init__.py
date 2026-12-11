"""Mock of the parts of river_client the worker uses. Records calls to MOCK_RIVER_LOG.

MOCK_RIVER_FAIL=1   forward_backward raises a provider-style error
MOCK_RIVER_SLOW=s   each training step sleeps s seconds (to test cancellation)
MOCK_RIVER_SAMPLE_TEXT=t   every sample returns t (e.g. a tool call)
MOCK_RIVER_NO_TOOLS=1      the renderer rejects tool definitions
MOCK_RIVER_BAD_CALLS=1     the renderer writes tool calls in a format the parser does not read
"""
import json
import os
import time

__version__ = "0.0-mock"


def _log(event, **kw):
    path = os.environ.get("MOCK_RIVER_LOG")
    if path:
        with open(path, "a") as f:
            f.write(json.dumps(dict(event=event, **kw)) + "\n")


class LoraConfig(object):
    def __init__(self, rank=16, train_attn=True, train_mlp=True, train_unembed=False, seed=None, alpha=None):
        self.rank, self.alpha, self.seed = rank, alpha, seed
        self.train_attn, self.train_mlp, self.train_unembed = train_attn, train_mlp, train_unembed


class _Result(object):
    def __init__(self, loss):
        self.metrics = {"loss": loss}


class _Checkpoint(object):
    def __init__(self, path):
        self.path = path


class _Model(object):
    def __init__(self, base_model, lora):
        self.base_model, self.lora, self.step = base_model, lora, 0

    def forward_backward(self, data, loss_fn="cross_entropy", **kw):
        if os.environ.get("MOCK_RIVER_FAIL") == "1":
            raise RuntimeError("worker 3: CUDA out of memory at microbatch 0")
        for d in data:
            assert len(d["input_ids"]) == len(d["weights"]), "misaligned example"
        time.sleep(float(os.environ.get("MOCK_RIVER_SLOW", "0")))
        _log("forward_backward", n=len(data), loss_fn=loss_fn)
        return _Result(2.0 / (self.step + 1))

    def optim_step(self, lr, weight_decay=0.0, grad_clip_norm=None, idempotency_key=None, **kw):
        self.step += 1
        _log("optim_step", lr=lr, key=idempotency_key)

    def save_weights(self, name, mode="training", immutable=False, **kw):
        _log("save_weights", name=name, mode=mode, immutable=immutable)
        return _Checkpoint("river://mock-session/sampler_weights/" + name)


class _Session(object):
    session_id = "mock-session"

    def __enter__(self):
        return self

    def __exit__(self, *a):
        return False

    def create_model(self, base_model, lora=None, **kw):
        _log("create_model", base_model=base_model, rank=lora.rank, alpha=lora.alpha, seed=lora.seed)
        return _Model(base_model, lora)


class _Sample(object):
    def __init__(self, text):
        self.text = text


class Client(object):
    def __init__(self, api_key, endpoint="api.river.ai", **kw):
        if not api_key.startswith("rv_"):
            raise RuntimeError("AuthenticationError: invalid API key")

    def session(self, **tags):
        _log("session", tags=tags)
        return _Session()

    def sample(self, prompts, base_model, checkpoint=None, max_tokens=256, temperature=1.0, stop=None, **kw):
        _log("sample", n=len(prompts), base_model=base_model, checkpoint=checkpoint, temperature=temperature)
        _log("sample_prompts", prompts=prompts)
        if os.environ.get("MOCK_RIVER_SAMPLE_TEXT"):
            return [_Sample(os.environ["MOCK_RIVER_SAMPLE_TEXT"]) for p in prompts]
        who = "tuned" if checkpoint else "base"
        return [_Sample("%s answer to: %s" % (who, p.split("<user> ")[-1].split("\n")[0])) for p in prompts]
