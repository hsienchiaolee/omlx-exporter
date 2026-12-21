#!/usr/bin/env python3
"""Build omlx-analytics.json (Grafana dashboard), written next to this script.

Cost + Serving Stats tiles each show All-Time (exporter counters from oMLX
`stats?scope=alltime`, cumulative since oMLX server start — reset on restart)
vs Range (`increase(...[$__range])`, follows the Grafana time picker).
API-cost comparison leads. Regenerate after editing: `python3 build_dashboard.py`.

Output path override: `python3 build_dashboard.py [path/to/dashboard.json]`.
"""
import json
import os
import sys

DS = {"type": "prometheus", "uid": "${DATA_SOURCE}"}
_panels = []
_pid = [10]
Y = [0]


def nid():
    _pid[0] += 1
    return _pid[0]


def row(title):
    _panels.append({
        "collapsed": False, "gridPos": {"h": 1, "w": 24, "x": 0, "y": Y[0]},
        "id": nid(), "panels": [], "title": title, "type": "row",
    })
    Y[0] += 1


def place(items, h, w=6):
    """items: panels (width w) or (panel, width) tuples. Wraps at 24."""
    x = 0
    y = Y[0]
    for item in items:
        p, pw = item if isinstance(item, tuple) else (item, w)
        if x + pw > 24:
            y += h
            x = 0
        p["gridPos"] = {"h": h, "w": pw, "x": x, "y": y}
        _panels.append(p)
        x += pw
    Y[0] = y + h


def target(expr, refid="A", legend=None, instant=False, fmt=None, hidden=False):
    t = {"datasource": DS, "editorMode": "code", "expr": expr, "hide": hidden,
         "refId": refid}
    if legend:
        t["legendFormat"] = legend
    if instant:
        t["instant"] = True
        t["range"] = False
    if fmt:
        t["format"] = fmt
    return t


def stat_pair(title, tgt, unit="", desc="", decimals=None):
    """One tile showing each target's last value, side by side, legend-labeled.

    Panels carry the ${DATA_SOURCE} datasource template variable so the
    dashboard is self-contained under file provisioning.
    """
    defaults = {"unit": unit, "decimals": decimals,
                "thresholds": {"mode": "absolute",
                               "steps": [{"color": "green", "value": None}]}}
    return {
        "datasource": DS,
        "description": desc,
        "fieldConfig": {"defaults": defaults, "overrides": []},
        "id": nid(),
        "options": {"colorMode": "value", "graphMode": "none",
                    "justifyMode": "center", "orientation": "auto",
                    "reduceOptions": {"calcs": ["lastNotNull"], "fields": "", "values": False},
                    "textMode": "auto", "wideLayout": True},
        "targets": tgt, "title": title, "type": "stat",
    }


def ts(title, tgt, unit="", desc="", tr=None):
    return {
        "datasource": DS,
        "description": desc,
        "fieldConfig": {"defaults": {"unit": unit, "custom": {
            "drawStyle": "line", "lineWidth": 1, "fillOpacity": 10,
            "showPoints": "auto", "spanNulls": False}}, "overrides": []},
        "id": nid(),
        "options": {"legend": {"displayMode": "table", "placement": "bottom",
                               "showLegend": True},
                    "tooltip": {"mode": "multi", "sort": "desc"}},
        "targets": tgt, "title": title, "type": "timeseries",
        "transformations": tr or [],
    }


# ---------------------------------------------------------------- pricing / cost math
PROVIDERS = {
    "anthropic": ("Anthropic", "3", "0.30", "15"),
    "openai": ("OpenAI", "1.25", "0.125", "10"),
    "openrouter": ("OpenRouter", "3", "0.30", "15"),
}
PRICING_NOTES = {
    "anthropic": "Defaults = Claude Sonnet-class: $3/$0.30/$15 per M tokens. "
                 "Opus: 15/1.50/75. Haiku: 0.80/0.08/4.",
    "openai": "Defaults = GPT-5-class: $1.25/$0.125/$10 per M tokens. "
              "GPT-4.1: 2/0.50/8.",
    "openrouter": "Defaults = Anthropic passthrough: $3/$0.30/$15. OpenRouter prices "
                  "vary by provider route; set the route you actually compare against.",
}
COST_DESC = ("What this usage would have cost via API. Prices ($/M tokens) are dashboard "
             "variables; cached prompt tokens priced at cache-read. Cache-write premiums "
             "(e.g. Anthropic +25%) are not modelled. Running oMLX locally: $0.")
ALLTIME_DESC = ("All-Time = cumulative since oMLX server start (resets on oMLX restart, "
                "cf. omlx_uptime_seconds). Range = the selected time range.")


def _cnt(kind, win=""):
    """sum() over the counter, 0 when the series is null-omitted (e.g. fresh
    server with no cached tokens). `win` selects the increase() window."""
    sel = f'omlx_tokens_total{{kind="{kind}"}}'
    inner = f"increase({sel}[{win}])" if win else sel
    return f"(sum({inner}) or vector(0))"


def cost_expr(p, win=""):
    """(prompt − cached)×$input + cached×$cache-read + completion×$output, /1e6.

    Empty-vector guards keep a missing `cached` series from silently dropping
    the prompt term (vector binops drop unmatched series).
    """
    return (
        f"(_cnt_prompt - _cnt_cached) * ($cost_{p}_input / 1000000)\n"
        f" + _cnt_cached * ($cost_{p}_cached / 1000000)\n"
        f" + _cnt_completion * ($cost_{p}_output / 1000000)"
        .replace("_cnt_prompt", _cnt("prompt", win))
        .replace("_cnt_cached", _cnt("cached", win))
        .replace("_cnt_completion", _cnt("completion", win))
    )


# ================================================================ 1. Cost
row("Estimated API cost (prices: dashboard variables)")
place([
    stat_pair("Anthropic", [
        target(cost_expr("anthropic"), legend="All-Time"),
        target(cost_expr("anthropic", win="$__range"), legend="Range"),
    ], unit="currencyUSD", desc=COST_DESC + " " + ALLTIME_DESC),
    stat_pair("OpenAI", [
        target(cost_expr("openai"), legend="All-Time"),
        target(cost_expr("openai", win="$__range"), legend="Range"),
    ], unit="currencyUSD", desc=COST_DESC + " " + ALLTIME_DESC),
    stat_pair("OpenRouter", [
        target(cost_expr("openrouter"), legend="All-Time"),
        target(cost_expr("openrouter", win="$__range"), legend="Range"),
    ], unit="currencyUSD", desc=COST_DESC + " " + ALLTIME_DESC),
], 5, 8)

# ================================================================ 2. Serving stats
row("Serving Stats")
INCR = 'increase(omlx_tokens_total{{kind="{kind}"}}[$__range])'
place([
    stat_pair("Requests", [
        target("sum(omlx_requests_total)", legend="All-Time"),
        target("sum(increase(omlx_requests_total[$__range]))", legend="Range"),
    ], unit="short", desc=ALLTIME_DESC),
    stat_pair("Total Prefill Tokens", [
        target('sum(omlx_tokens_total{kind="prompt"})', legend="All-Time"),
        target(f"sum({INCR.format(kind='prompt')})", legend="Range"),
    ], unit="short", desc="Prompt tokens (includes cached). " + ALLTIME_DESC),
    stat_pair("Output Tokens", [
        target('sum(omlx_tokens_total{kind="completion"})', legend="All-Time"),
        target(f"sum({INCR.format(kind='completion')})", legend="Range"),
    ], unit="short", desc="Completion (output) tokens generated. " + ALLTIME_DESC),
    stat_pair("Cached Tokens", [
        target('sum(omlx_tokens_total{kind="cached"})', legend="All-Time"),
        target(f"sum({INCR.format(kind='cached')})", legend="Range"),
    ], unit="short", desc="Prompt tokens served from cache. " + ALLTIME_DESC),
], 5, 6)
place([
    stat_pair("Cache Efficiency", [
        target("avg(omlx_cache_efficiency) / 100", legend="All-Time"),
        target(f"{_cnt('cached', '$__range')} / clamp_min({_cnt('prompt', '$__range')}, 1)",
               legend="Range"),
    ], unit="percentunit", decimals=1,
        desc="cached / prompt tokens; 0% when the range has no traffic. " + ALLTIME_DESC),
    stat_pair("Prompt Processing (excl. cached)", [
        target("avg(omlx_avg_prefill_tps)"),
    ], unit="short", decimals=1,
        desc="Mean prefill tokens/s since oMLX server start (title mirrors oMLX's "
             "own dashboard; oMLX reports lifetime means only)."),
    stat_pair("Token Generation", [
        target("avg(omlx_avg_generation_tps)"),
    ], unit="short", decimals=1,
        desc="Mean generation tokens/s since oMLX server start."),
], 5, 8)

# ================================================================ 3. Throughput
row("Throughput")
daily = ts(
    "Token Usage by Day",
    [
        target('sum(increase(omlx_tokens_total{kind="prompt"}[1d]))', legend="prompt"),
        target('sum(increase(omlx_tokens_total{kind="completion"}[1d]))',
               legend="completion"),
    ],
    unit="short",
    desc="Prompt + completion tokens per 24h window (rolling, anchored to now — "
         "not calendar days). Counters reset on oMLX restart; increase() handles "
         "it. Set the time range to the last 7 days or more.",
)
daily["interval"] = "1d"
daily["maxDataPoints"] = 31
daily["fieldConfig"]["defaults"]["custom"].update(
    {"drawStyle": "bars", "fillOpacity": 70, "showPoints": "never"})
place([
    ts("Requests / second",
       [target("sum(rate(omlx_requests_total[$__rate_interval]))", legend="requests/s")],
       unit="reqps", desc="Resets on oMLX restart; rate() handles the reset."),
    ts("Tokens / second",
       [target('sum by (kind) (rate(omlx_tokens_total{kind!="cached"}[$__rate_interval]))',
               legend="{{kind}}"),
        target('sum by (kind) (rate(omlx_tokens_total{kind="cached"}[$__rate_interval]))',
               legend="cached (subset of prompt)", hidden=True)],
       unit="cps", desc="prompt includes cached; toggle the cached series in the legend."),
    daily,
], 8, 8)

# ================================================================ 4. Live state
row("Live state")
place([
    ts("Requests in flight / queued",
       [target("omlx_active_requests", legend="active"),
        target("omlx_waiting_requests", legend="waiting")], unit="short"),
    ts("Model memory (loaded models)",
       [target('omlx_model_memory_bytes{kind="actual"}', legend="{{model}}")],
       unit="bytes", desc="Resident model footprints; series absent = model unloaded."),
    ts("Memory pool & pressure",
       [target('omlx_model_memory_pool_bytes{kind="used"}', legend="pool used"),
        target('omlx_model_memory_pool_bytes{kind="max"}', legend="pool max"),
        target('omlx_memory_pressure_bytes{level="current"}', legend="pressure current"),
        target('omlx_memory_pressure_bytes{level="soft"}', legend="pressure soft"),
        target('omlx_memory_pressure_bytes{level="hard"}', legend="pressure hard")],
       unit="bytes"),
], 7, 8)

# ================================================================ Variables
variables = [
    # Self-contained datasource binding: panels reference ${DATA_SOURCE},
    # so file provisioning and JSON import never depend on default-DS state.
    # The label is what the picker bar shows; the name stays internal.
    {"name": "DATA_SOURCE", "label": "Data source", "type": "datasource",
     "query": "prometheus",
     "refresh": 1, "current": {"text": "prometheus", "value": "prometheus"},
     "hide": 0, "includeAll": False, "multi": False, "options": [], "regex": "",
     "skipUrlSync": False},
]  # panels use the time picker; only datasource + provider prices are variables
for p, (label, i, c, o) in PROVIDERS.items():
    for kind, val, klabel in (("input", i, "input"), ("cached", c, "cache-read"),
                              ("output", o, "output")):
        variables.append({
            "name": f"cost_{p}_{kind}", "type": "textbox",
            "label": f"{label} $/M {klabel}",
            "query": val, "current": {"text": val, "value": val},
            "description": f"USD per million {klabel} tokens for {label}. {PRICING_NOTES[p]}",
        })

dash = {
    "annotations": {"list": [{"builtIn": 1,
                              "datasource": {"type": "grafana", "uid": "-- Grafana --"},
                              "enable": True, "hide": True,
                              "iconColor": "rgba(0, 211, 255, 1)",
                              "name": "Annotations & Alerts", "type": "dashboard"}]},
    "description": "oMLX analytics: API-cost comparison and Serving Stats, each in "
                   "All-Time (since oMLX server start) and Range (the selected time "
                   "range) variants, plus throughput trends and live state. Prices "
                   "are dashboard variables.",
    "editable": True, "fiscalYearStartMonth": 0, "graphTooltip": 1, "id": None,
    "links": [], "panels": _panels, "refresh": "1m", "schemaVersion": 39,
    "tags": ["omlx", "mlx", "llm", "cost"], "templating": {"list": variables},
    "time": {"from": "now-7d", "to": "now"}, "timepicker": {}, "timezone": "",
    "title": "oMLX Analytics & API Cost Comparison", "uid": "omlx-analytics",
    "version": 1, "weekStart": "",
}

# Grafana rejects duplicate refIds within a panel; guarantee uniqueness.
for p in _panels:
    for i, t in enumerate(p.get("targets", [])):
        t["refId"] = chr(ord("A") + i)

out = (sys.argv[1] if len(sys.argv) > 1 else
       os.path.join(os.path.dirname(os.path.abspath(__file__)), "omlx-analytics.json"))
with open(out, "w") as f:
    json.dump(dash, f, indent=2)
    f.write("\n")
print("wrote", out, "panels:", len(_panels))
