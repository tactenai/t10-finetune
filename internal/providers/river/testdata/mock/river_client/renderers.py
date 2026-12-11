import json
import os


class _Example(object):
    def __init__(self, ids, weights):
        self.input_ids, self.weights = ids, weights

    def to_dict(self):
        return {"input_ids": self.input_ids, "attention_mask": [1] * len(self.input_ids), "weights": self.weights}


class _Renderer(object):
    def build_training_example(self, messages, max_length=None, **kw):
        ids, weights = [], []
        for m in messages:
            toks = [len(w) for w in m["content"].split()] or [0]
            ids += toks
            weights += [1.0 if m["role"] == "assistant" else 0.0] * len(toks)
        if max_length:
            ids, weights = ids[:max_length], weights[:max_length]
        return _Example(ids, weights)

    def build_prompt_str(self, messages, tools=None, add_generation_prompt=True, **kw):
        if tools is not None and os.environ.get("MOCK_RIVER_NO_TOOLS") == "1":
            raise TypeError("build_prompt_str() got an unexpected keyword argument 'tools'")
        out = ""
        if tools:
            out += "tools: %s\n" % json.dumps([t["function"]["name"] for t in tools])
        if os.environ.get("MOCK_RIVER_UNSTABLE") == "1" and len(messages) > 2:
            out = "system: long conversation\n" + out  # breaks prefix stability
        for m in messages:
            out += "<%s> %s\n" % (m["role"], m.get("content", ""))
            for c in m.get("tool_calls") or []:
                call = json.dumps({"name": c["function"]["name"], "arguments": json.loads(c["function"]["arguments"])})
                if os.environ.get("MOCK_RIVER_BAD_CALLS") == "1":
                    out += "<call> %s </call>\n" % call  # not the format the model's parser reads
                else:
                    out += "<tool_call> %s </tool_call>\n" % call
            out += "<end>\n"
        if add_generation_prompt:
            out += "<assistant>\n"
        return out

    def get_stop_strings(self):
        return ["<|end|>"]


class _Tokenizer(object):
    """Whitespace tokenizer: each word maps to a stable small integer."""

    def encode(self, text, add_special_tokens=True):
        return [sum(ord(c) for c in w) % 50000 for w in text.split()]


_Renderer.tokenizer = _Tokenizer()


def get_renderer(model_name, **kw):
    return _Renderer()
