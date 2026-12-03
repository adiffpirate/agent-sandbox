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
if web:
    web_cfg = cfg.get("web")
    if not isinstance(web_cfg, dict):
        web_cfg = cfg["web"] = {}
    web_cfg.update({"backend": web, "search_backend": web,
                    "extract_backend": web})
    plugins = cfg.get("plugins")
    if not isinstance(plugins, dict):
        plugins = cfg["plugins"] = {}
    enabled = plugins.get("enabled")
    if not isinstance(enabled, list):
        enabled = plugins["enabled"] = []
    if web not in enabled:
        enabled.append(web)
else:
    web_cfg = cfg.get("web")
    if isinstance(web_cfg, dict):
        for owned in ("backend", "search_backend", "extract_backend"):
            web_cfg.pop(owned, None)
    if web_cfg is None or web_cfg == {}:
        cfg.pop("web", None)
    plugins = cfg.get("plugins")
    if isinstance(plugins, dict):
        enabled = plugins.get("enabled")
        if isinstance(enabled, list):
            plugins["enabled"] = [one for one in enabled if one != plugin]
yaml.safe_dump(cfg, open(path, "w"), sort_keys=False)
