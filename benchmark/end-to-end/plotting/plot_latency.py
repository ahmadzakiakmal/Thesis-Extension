"""Plot the latest end-to-end benchmark summaries by node scenario.

Run with Python 3: python plot_latency.py
The SVG is written beside this script. No third-party packages are needed.
"""

import argparse
from datetime import datetime
import json
import math
import re
import sys
from pathlib import Path
from xml.sax.saxutils import escape


HERE = Path(__file__).resolve().parent
DEFAULT_RECORDS = HERE.parent / "records"
METHODS = {"SharPer": "sharper", "PBFT": "pbft", "Proposed": "proposed"}
LEGACY_CONFIGS = {
    8: {"SharPer": "sharper_n8", "PBFT": "pbft_n7", "Proposed": "proposed_n4_l2n4"},
    12: {"SharPer": "sharper_n12", "PBFT": "pbft_n10", "Proposed": "proposed_n4_l2n8"},
}


def latest_summary(paths):
    """Select the newest run by its filename timestamp."""
    candidates = []
    for path in paths:
        match = re.search(r"_(\d{8}_\d{6})_summary\.json$", path.name)
        if match:
            timestamp = datetime.strptime(match.group(1), "%Y%m%d_%H%M%S")
            candidates.append((timestamp, path.stat().st_mtime_ns, str(path), path))
    # Modification time and path provide deterministic tie-breaking for equal run timestamps.
    return max(candidates)[-1] if candidates else None


def load_summaries(records):
    summaries = {}
    if not records.is_dir():
        raise ValueError("Records directory not found: " + str(records))
    folders = {}
    for folder in records.iterdir():
        match = re.fullmatch(r"scenario-(\d+)", folder.name)
        if folder.is_dir() and match:
            folders[int(match.group(1))] = folder
    legacy_scenarios = set()
    # Root-level files predate scenario folders.
    for scenario, configs in LEGACY_CONFIGS.items():
        if any(next(records.glob("e2e_" + config + "_c100_*_summary.json"), None)
               for config in configs.values()):
            legacy_scenarios.add(scenario)
    scenarios = sorted(set(folders) | legacy_scenarios)
    for scenario in scenarios:
        selected = {}
        folder = folders.get(scenario)
        has_scenario_records = folder is not None and any(folder.rglob("e2e_*_c100_*_summary.json"))
        for method, prefix in METHODS.items():
            source = latest_summary(folder.rglob("e2e_" + prefix + "_*_c100_*_summary.json")) if folder else None
            if source is None and not has_scenario_records and scenario in LEGACY_CONFIGS:
                config = LEGACY_CONFIGS[scenario][method]
                source = latest_summary(records.glob("e2e_" + config + "_c100_*_summary.json"))
                if source:
                    print("Using legacy root record: " + str(source), file=sys.stderr)
            if source is None:
                print("Skipping scenario-{} because {} has no c100 summary.".format(scenario, method), file=sys.stderr)
                break
            selected[method] = source
        if len(selected) != len(METHODS):
            continue
        for method, source in selected.items():
            print("{}-node {}: {}".format(scenario, method, source))
            data = json.loads(source.read_text(encoding="utf-8"))
            if data["baseline"] != METHODS[method] or data["concurrency"] != 100:
                raise ValueError("Unexpected configuration in " + str(source))
            for field in (["avg_end_to_end_latency_ms", "avg_l2_execution_latency_ms"]
                          if method == "Proposed" else ["avg_end_to_end_latency_ms"]):
                value = data[field]
                if not isinstance(value, (int, float)) or not math.isfinite(value) or value < 0:
                    raise ValueError("Invalid {} in {}".format(field, source))
            summaries[method, scenario] = data
    if not summaries:
        raise ValueError("No complete scenarios with c100 summaries found in " + str(records))
    return summaries


def marker(shape, x, y, color):
    if shape == "square":
        return '<rect x="{:.1f}" y="{:.1f}" width="10" height="10" rx="1" fill="{}"/>'.format(x-5, y-5, color)
    if shape == "diamond":
        return '<path d="M {:.1f} {:.1f} l 6 6 -6 6 -6 -6 Z" fill="{}"/>'.format(x, y-6, color)
    if shape == "triangle":
        return '<path d="M {:.1f} {:.1f} l 6 11 h -12 Z" fill="{}"/>'.format(x, y-6, color)
    return '<circle cx="{:.1f}" cy="{:.1f}" r="5" fill="{}"/>'.format(x, y, color)


def draw(summaries):
    scenarios = sorted({scenario for _, scenario in summaries})
    series = [
        ("SharPer", "SharPer", "avg_end_to_end_latency_ms", "#087f70", "circle", ""),
        ("PBFT", "PBFT", "avg_end_to_end_latency_ms", "#c15c14", "square", ""),
        ("Proposed - end-to-end", "Proposed", "avg_end_to_end_latency_ms", "#315eb5", "diamond", ""),
        ("Proposed - L2 execution", "Proposed", "avg_l2_execution_latency_ms", "#8053a4", "triangle", "8 5"),
    ]
    width, height = max(940, 300 + 200 * (len(scenarios) - 1)), 600
    left, right, top, bottom = 112, width - 60, 116, 452
    maximum = max(summaries[method, n][field] for _, method, field, *_ in series for n in scenarios)
    step = max(100, math.ceil(maximum / 5 / 100) * 100)
    ceiling = step * 5
    if len(scenarios) == 1:
        xs = [(left + right) / 2]
    else:
        start, end = left + 80, right - 80
        xs = [start + i * (end - start) / (len(scenarios) - 1) for i in range(len(scenarios))]

    def y(value):
        return bottom - value / ceiling * (bottom - top)

    svg = ['<svg xmlns="http://www.w3.org/2000/svg" width="{}" height="{}" viewBox="0 0 {} {}" role="img" aria-labelledby="title desc">'.format(width, height, width, height),
           '<title id="title">Average benchmark latency by node scenario</title>',
           '<desc id="desc">Line graph comparing SharPer, PBFT, and proposed end-to-end and L2 execution latency by node scenario.</desc>',
           '<rect width="{}" height="{}" fill="#ffffff"/>'.format(width, height),
           '<g font-family="Arial, Helvetica, sans-serif" fill="#202b3c">']

    def label(x, yy, content, size=14, extra=""):
        svg.append('<text x="{}" y="{}" font-size="{}" {}>{}</text>'.format(round(x, 1), round(yy, 1), size, extra, escape(str(content))))

    label(36, 42, "Average latency by node scenario", 27, 'font-weight="700"')
    label(36, 69, "Concurrency 100 - lower is better", 15, 'fill="#58677a"')
    label(left, 99, "Latency (ms)", 14, 'font-weight="600"')
    for i in range(6):
        value = i * step
        yy = y(value)
        svg.append('<path d="M {} {:.1f} H {}" stroke="#dce3eb" stroke-width="1"/>'.format(left, yy, right))
        label(left - 12, yy + 5, value, 13, 'text-anchor="end" fill="#58677a"')
    svg.append('<path d="M {} {} V {} H {}" fill="none" stroke="#8190a3" stroke-width="1.3"/>'.format(left, top, bottom, right))

    for _, method, field, color, shape, dash in series:
        coords = [(x, y(summaries[method, n][field])) for x, n in zip(xs, scenarios)]
        path = " ".join("{} {:.1f} {:.1f}".format("M" if i == 0 else "L", x, yy)
                        for i, (x, yy) in enumerate(coords))
        svg.append('<path d="{}" fill="none" stroke="{}" stroke-width="3" stroke-linecap="round" {} />'.format(
            path, color, 'stroke-dasharray="{}"'.format(dash) if dash else ""))

    for x, n in zip(xs, scenarios):
        points = []
        for _, method, field, color, shape, _ in series:
            value = summaries[method, n][field]
            yy = y(value)
            svg.append(marker(shape, x, yy, color))
            points.append((yy, value, color))
        # Separate nearby value labels while keeping markers at their measured values.
        labels = []
        for yy, value, color in sorted(points):
            position = max(yy - 10, labels[-1][0] + 16 if labels else top + 12)
            labels.append((position, value, color))
        overflow = max(0, labels[-1][0] - (bottom - 2))
        for position, value, color in labels:
            label(x + 10, position - overflow, "{:.1f}".format(value), 13, 'fill="{}" font-weight="700"'.format(color))
        label(x, 479, "{}-node".format(n), 15, 'text-anchor="middle" font-weight="600"')

    svg.append('<path d="M 36 504 H {}" stroke="#dce3eb"/>'.format(width - 36))
    for index, (name, _, _, color, shape, dash) in enumerate(series):
        x = 50 + (index % 2) * (width // 2)
        yy = 533 + (index // 2) * 32
        svg.append('<path d="M {} {} h 32" stroke="{}" stroke-width="3" {} />'.format(
            x, yy - 5, color, 'stroke-dasharray="{}"'.format(dash) if dash else ""))
        svg.append(marker(shape, x + 16, yy - 5, color))
        label(x + 43, yy, name, 15)
    svg.append('</g></svg>')
    return "\n".join(svg) + "\n"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--records", type=Path, default=DEFAULT_RECORDS)
    parser.add_argument("--output", type=Path, default=HERE / "average_latency.svg")
    args = parser.parse_args()
    summaries = load_summaries(args.records)
    args.output.write_text(draw(summaries), encoding="utf-8")
    print("Wrote {}".format(args.output))


if __name__ == "__main__":
    main()
