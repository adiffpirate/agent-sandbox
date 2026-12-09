import sys, yaml
path = sys.argv[1]
try:
    cfg = yaml.safe_load(open(path)) or {}
except (OSError, ValueError):
    cfg = {}
if not isinstance(cfg, dict):
    cfg = {}
model_cfg = cfg.get("model")
if not isinstance(model_cfg, dict):
    model_cfg = cfg["model"] = {}
model_cfg.update({"default": "code", "provider": "custom",
                  "base_url": "http://10.0.2.100:11434/v1"})
mem = cfg.get("memory")
if not isinstance(mem, dict):
    mem = cfg["memory"] = {}
mem.setdefault("memory_enabled", True)
mem.setdefault("user_profile_enabled", True)
web = ""
plugin = "asb"
owned = ("backend", "search_backend", "extract_backend", "keyless_fallback")
web_cfg = cfg.get("web")
if isinstance(web_cfg, dict):
    for key in owned:
        web_cfg.pop(key, None)
if web:
    if isinstance(web_cfg, dict):
        web_cfg["keyless_fallback"] = False
    elif web_cfg is None:
        web_cfg = cfg["web"] = {"keyless_fallback": False}
    # a malformed scalar web block is left alone (ownership precision): the
    # owned keys are absent from it either way
    plugins = cfg.get("plugins")
    if not isinstance(plugins, dict):
        plugins = cfg["plugins"] = {}
    enabled = plugins.get("enabled")
    if not isinstance(enabled, list):
        enabled = plugins["enabled"] = []
    if web not in enabled:
        enabled.append(web)
    entries = plugins.get("entries")
    if not isinstance(entries, dict):
        entries = plugins["entries"] = {}
    row = entries.get(web)
    if not isinstance(row, dict):
        row = entries[web] = {}
    row["allow_tool_override"] = True
else:
    plugins = cfg.get("plugins")
    if isinstance(plugins, dict):
        enabled = plugins.get("enabled")
        if isinstance(enabled, list):
            plugins["enabled"] = [one for one in enabled if one != plugin]
        entries = plugins.get("entries")
        if isinstance(entries, dict):
            entries.pop(plugin, None)
            if not entries:
                plugins.pop("entries", None)
if web_cfg is None or web_cfg == {}:
    cfg.pop("web", None)
yaml.safe_dump(cfg, open(path, "w"), sort_keys=False)
