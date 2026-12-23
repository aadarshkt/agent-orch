"""Prints the opencode config for one trial (run.sh exports it as
OPENCODE_CONFIG_CONTENT, which opencode reads on top of its other configs).

Every provider points at the gateway, with the per-trial gateway key, and
the trial's model is registered so one newer than opencode's built-in
catalog still resolves.
"""
import json, os
env = os.environ
model = env["MODEL"]
provider, model_id = model.split("/", 1)
providers = {
    # Zen's free (and paid) models answer under /inference/<wire>/v1.
    "opencode": {"options": {"baseURL": env["OPENCODE_BASE_URL"].rstrip("/") + "/inference/openai/v1"}},
}
if env.get("OPENROUTER_BASE_URL"):
    providers["openrouter"] = {"options": {"baseURL": env["OPENROUTER_BASE_URL"], "apiKey": env.get("OPENROUTER_API_KEY", "")}}
if env.get("ANTHROPIC_BASE_URL"):
    providers["anthropic"] = {"options": {"baseURL": env["ANTHROPIC_BASE_URL"].rstrip("/") + "/v1", "apiKey": env.get("ANTHROPIC_API_KEY", "")}}
providers.setdefault(provider, {}).setdefault("models", {})[model_id] = {}
print(json.dumps({
    "autoupdate": False,
    "share": "disabled",
    "model": model,
    # Titles and summaries use the small model; the default is a paid one.
    "small_model": model,
    "provider": providers,
    # Nobody is there to answer a prompt, and the sandbox is the boundary.
    "permission": {"edit": "allow", "bash": "allow", "external_directory": "allow", "webfetch": "deny"},
}))
