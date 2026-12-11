# Tacten Tune's own smoke check, run by a t10 project's `make smoke` after the shared ones:
# the module has no agent of its own, so a foundation agent's turn must reach its tools.
# check, turn, tool_calls, SCRIPTED and module are given by the project's smoke script.
if SCRIPTED:
    session, messages = turn("assistant", "Which fine-tune projects can I open? [tune]")
    calls = tool_calls(session) if session else []
    check("an assistant turn's tool call reached t10-tune through ai-gateway-tools",
          any(c.get("target", "").startswith("server:tune/") and c.get("outcome") == "ok" for c in calls), f"{calls}"[-300:])
