#!/usr/bin/env python3
"""Build omlx-analytics.json (Grafana dashboard), written next to this script.

Cost leads: one table applying each reference model's provider list prices to
the whole workload. Prices come from the exporter's opt-in `--prices
openrouter` poll (omlx_price_usd_per_million_tokens), so the dashboard carries
no price variables. Serving Stats tiles each show All-Time (exporter counters
from oMLX `stats?scope=alltime`: cumulative totals persisted by oMLX — see
ALLTIME_DESC) vs Range (`increase(...[$__range])`, follows the Grafana time
picker). Regenerate after editing: `python3 build_dashboard.py`.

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
# Cost-table rows = the models the exporter prices (its --price-models
# allowlist); the exporter's opt-in --prices openrouter poll supplies
# per-M-token list prices. Reference set chosen Dec 2026: Opus 5.5, Sonnet
# 5.5, GPT-6-sol/luna/astra, and the current Qwen flash (the Qwen row tracks
# the live price of whatever slug is allowlisted).
COST_DESC = (
    "What this workload would have cost at provider list prices: each row applies one "
    "reference model's prices to the whole workload (usage counters carry no model "
    "label). Formula: (prompt − cached)×cache-write + cached×cache-read + "
    "completion×output, per million tokens; a missing cache-write/read premium falls "
    "back to the input price, and a model with no output (or input) price is omitted. "
    "Prices come from the exporter's opt-in `--prices "
    "openrouter` poll (daily refresh); rows are empty while it is disabled. Not "
    "modelled: long-context price tiers, cache-TTL re-writes, non-token fees. "
    "Running oMLX locally: $0.")
ALLTIME_DESC = ("All-Time = cumulative totals persisted by oMLX (~/.omlx/stats.json; "
                "cleared via oMLX's own clear controls). Range = the selected time range.")


def _cnt(kind, win=""):
    """sum() over the counter, 0 when the series is null-omitted (e.g. fresh
    server with no cached tokens). `win` selects the increase() window."""
    sel = f'omlx_tokens_total{{kind="{kind}"}}'
    inner = f"increase({sel}[{win}])" if win else sel
    return f"(sum({inner}) or vector(0))"


def _price(direction):
    return f'sum by (model) (omlx_price_usd_per_million_tokens{{direction="{direction}"}})'


def cost_expr(win=""):
    """(prompt − cached)×cache-write + cached×cache-read + completion×output, /1e6.

    One instant query, one series per priced model: each price family series
    (model-labeled; rows = the exporter's --price-models allowlist) is the
    many side of `on() group_left()` against the unlabeled scalar counts, so
    the model label survives as the table's row key. A model lacking a
    cache-write/read series falls back to its input price (no-premium models
    price identically); a model with no output (or input) series drops out of
    the table (every term needs it). With --prices off every term is empty:
    the table is no-data, never $0.
    """
    p, c, x = _cnt("prompt", win), _cnt("cached", win), _cnt("completion", win)
    cw = f"({_price('cache_write')} or {_price('input')})"
    cr = f"({_price('cache_read')} or {_price('input')})"
    out = _price("output")
    return (
        f"(({cw} * on() group_left() ({p} - {c})\n"
        f" + {cr} * on() group_left() {c}\n"
        f" + {out} * on() group_left() {x}) / 1e6)"
    )


# ================================================================ 1. Cost
row("Estimated API cost (exporter pricing: --prices openrouter)")


def cost_table():
    """One table: rows = priced models, columns = Model / Range / All-Time.

    Each target is an instant query yielding one series per model (model
    label from the group_left join; legend {{model}}). "Series to rows"
    converts each numeric-multi instant-table frame (Grafana >= 12 response
    style; per-series frames on older versions) into a model/Value table —
    the series column is keyed by the label name (model), NOT "Label".
    "Join by fields" then merges the two targets on that model key, and
    "Organize fields" renames Value #A/#B to Range/All-Time. (Join-by-labels
    is not an option: instant-table frames carry no joinable labels field.)
    """
    return {
        "datasource": DS,
        "description": COST_DESC + " " + ALLTIME_DESC,
        "fieldConfig": {"defaults": {
            "custom": {"align": "auto", "cellOptions": {"type": "auto"},
                       "filterable": False, "inspect": False},
            "decimals": 2, "unit": "currencyUSD"}, "overrides": []},
        "id": nid(),
        "options": {"showHeader": True,
                    "sortBy": [{"displayName": "All-Time", "desc": True}]},
        "targets": [
            # refid="A" twice is intentional: the end-of-file pass rewrites
            # refIds sequentially per panel (A, B, ...), giving the transforms
            # stable "Value #A"/"Value #B" names.
            target(cost_expr(win="$__range"), refid="A", legend="{{model}}",
                   instant=True, fmt="table"),
            target(cost_expr(), refid="A", legend="{{model}}",
                   instant=True, fmt="table"),
        ],
        "title": "Estimated API cost",
        "type": "table",
        "transformations": [
            {"id": "seriesToRows",
             "options": {"includeTime": False, "seriesToColumns": False}},
            {"id": "joinByField", "options": {"byField": "model", "mode": "outer"}},
            {"id": "organize", "options": {
                "excludeByName": {"Time": True, "Time #A": True, "Time #B": True},
                "indexByName": {},
                "renameByName": {"model": "Model", "Value #A": "Range",
                                 "Value #B": "All-Time"}}},
        ],
    }


# h=8: header + 6 model rows at small cell height, no scrollbar.
place([(cost_table(), 24)], 8)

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
    ], unit="short", desc="Prompt tokens (includes cached; see Cache Efficiency "
                          "for the cached share). " + ALLTIME_DESC),
    stat_pair("Output Tokens", [
        target('sum(omlx_tokens_total{kind="completion"})', legend="All-Time"),
        target(f"sum({INCR.format(kind='completion')})", legend="Range"),
    ], unit="short", desc="Completion (output) tokens generated. " + ALLTIME_DESC),
    stat_pair("Cache Efficiency", [
        target("avg(omlx_cache_efficiency) / 100", legend="All-Time"),
        target(f"{_cnt('cached', '$__range')} / clamp_min({_cnt('prompt', '$__range')}, 1)",
               legend="Range"),
    ], unit="percentunit", decimals=1,
        desc="cached / prompt tokens; 0% when the range has no traffic. " + ALLTIME_DESC),
], 5, 6)
place([
    stat_pair("Prompt Processing (excl. cached)", [
        target("avg(omlx_avg_prefill_tps)"),
    ], unit="short", decimals=1,
        desc="Mean prefill tokens/s over oMLX's lifetime (title mirrors oMLX's "
             "own dashboard; oMLX reports lifetime means only)."),
    stat_pair("Token Generation", [
        target("avg(omlx_avg_generation_tps)"),
    ], unit="short", decimals=1,
        desc="Mean generation tokens/s over oMLX's lifetime."),
], 5, 12)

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
         "not calendar days). increase() handles any counter reset. "
         "Set the time range to the last 7 days or more.",
)
daily["interval"] = "1d"
daily["maxDataPoints"] = 31
daily["fieldConfig"]["defaults"]["custom"].update(
    {"drawStyle": "bars", "fillOpacity": 70, "showPoints": "never"})
place([
    ts("Requests / second",
       [target("sum(rate(omlx_requests_total[$__rate_interval]))", legend="requests/s")],
       unit="reqps", desc="rate() handles any counter reset."),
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
]  # panels use the time picker; the datasource picker is the only variable

dash = {
    "annotations": {"list": [{"builtIn": 1,
                              "datasource": {"type": "grafana", "uid": "-- Grafana --"},
                              "enable": True, "hide": True,
                              "iconColor": "rgba(0, 211, 255, 1)",
                              "name": "Annotations & Alerts", "type": "dashboard"}]},
    "description": "oMLX analytics: API-cost comparison priced by the exporter's "
                   "opt-in OpenRouter poll and Serving Stats, counter tiles in "
                   "All-Time (cumulative totals) and Range (the selected time "
                   "range) variants, plus throughput trends and live state.",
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
