"""Plot the 8-node and 12-node end-to-end benchmark summaries.

Run with Python 3: python plot_latency.py
The SVG is written beside this script. No third-party packages are needed.
"""

import argparse
from datetime import datetime
import json
import math
import re
from pathlib import Path
from xml.sax.saxutils import escape


HERE = Path(__file__).resolve().parent
DEFAULT_RECORDS = HERE.parent / "records"
CONFIGS = {
    "SharPer": ("sharper_n8", "sharper_n12"),
    "PBFT": ("pbft_n7", "pbft_n10"),
    "Proposed": ("proposed_n4_l2n4", "proposed_n4_l2n8"),
}


def latest_summary(records, config):
    """Select by the run timestamp in the filename, including nested records."""
    candidates = []
    for path in records.rglob("e2e_" + config + "_c100_*_summary.json"):
        match = re.search(r"_(\d{8}_\d{6})_summary\.json$", path.name)
        if match:
            timestamp = datetime.strptime(match.group(1), "%Y%m%d_%H%M%S")
            candidates.append((timestamp, path.stat().st_mtime_ns, str(path), path))
    if not candidates:
        raise ValueError("No timestamped c100 summary found for " + config)
    # Modification time and path provide deterministic tie-breaking for equal run timestamps.
    return max(candidates)[-1]


def load_summaries(records):
    summaries = {}
    for method, configs in CONFIGS.items():
        for scenario, config in zip((8, 12), configs):
            source = latest_summary(records, config)
            print("{}-node {}: {}".format(scenario, method, source))
            data = json.loads(source.read_text(encoding="utf-8"))
            # PBFT uses 7 and 10 replicas for the nominal 8- and 12-node scenarios.
            expected_nodes = {8: 7, 12: 10}[scenario] if method == "PBFT" else scenario
            if (data["baseline"] != method.lower() or data["concurrency"] != 100
                    or data["total_nodes"] != expected_nodes):
                raise ValueError("Unexpected configuration in " + str(source))
            for field in (["avg_end_to_end_latency_ms", "avg_l2_execution_latency_ms"]
                          if method == "Proposed" else ["avg_end_to_end_latency_ms"]):
                value = data[field]
                if not isinstance(value, (int, float)) or not math.isfinite(value) or value < 0:
                    raise ValueError("Invalid {} in {}".format(field, source))
            summaries[method, scenario] = data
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
    series = [
        ("SharPer", "SharPer", "avg_end_to_end_latency_ms", "#087f70", "circle", ""),
        ("PBFT", "PBFT", "avg_end_to_end_latency_ms", "#c15c14", "square", ""),
        ("Proposed · end-to-end", "Proposed", "avg_end_to_end_latency_ms", "#315eb5", "diamond", ""),
        ("Proposed · L2 execution", "Proposed", "avg_l2_execution_latency_ms", "#8053a4", "triangle", "8 5"),
    ]
    left, right, top, bottom = 112, 870, 116, 452
    maximum = max(summaries[method, n][field] for _, method, field, *_ in series for n in (8, 12))
    step = max(100, math.ceil(maximum / 5 / 100) * 100)
    ceiling = step * 5
    xs = (205, 725)

    def y(value):
        return bottom - value / ceiling * (bottom - top)

    svg = ['<svg xmlns="http://www.w3.org/2000/svg" width="940" height="656" viewBox="0 0 940 656" role="img" aria-labelledby="title desc">',
           '<title id="title">Average benchmark latency by node scenario</title>',
           '<desc id="desc">Line graph comparing SharPer, PBFT, and proposed end-to-end and L2 execution latency at 8-node and 12-node scenarios.</desc>',
           '<rect width="940" height="656" fill="#ffffff"/>',
           '<g font-family="Arial, Helvetica, sans-serif" fill="#202b3c">']

    def label(x, yy, content, size=14, extra=""):
        svg.append('<text x="{}" y="{}" font-size="{}" {}>{}</text>'.format(x, yy, size, extra, escape(str(content))))

    label(36, 42, "Average latency by node scenario", 27, 'font-weight="700"')
    label(36, 69, "100 workflows · concurrency 100 · lower is better", 15, 'fill="#58677a"')
    label(left, 99, "Latency (ms)", 14, 'font-weight="600"')
    for i in range(6):
        value = i * step
        yy = y(value)
        svg.append('<path d="M {} {:.1f} H {}" stroke="#dce3eb" stroke-width="1"/>'.format(left, yy, right))
        label(left-12, round(yy+5, 1), value, 13, 'text-anchor="end" fill="#58677a"')
    svg.append('<path d="M {} {} V {} H {}" fill="none" stroke="#8190a3" stroke-width="1.3"/>'.format(left, top, bottom, right))

    for name, method, field, color, shape, dash in series:
        values = [summaries[method, n][field] for n in (8, 12)]
        coords = [(x, y(v)) for x, v in zip(xs, values)]
        svg.append('<path d="M {:.1f} {:.1f} L {:.1f} {:.1f}" fill="none" stroke="{}" stroke-width="3" stroke-linecap="round" {} />'.format(
            *coords[0], *coords[1], color, 'stroke-dasharray="{}"'.format(dash) if dash else ""))
        for (x, yy), value in zip(coords, values):
            svg.append(marker(shape, x, yy, color))
            label(x+12, round(yy-10, 1), "{:.1f}".format(value), 13, 'fill="{}" font-weight="700"'.format(color))

    for x, scenario in zip(xs, (8, 12)):
        label(x, 479, "{}-node".format(scenario), 15, 'text-anchor="middle" font-weight="600"')
    svg.append('<path d="M 36 504 H 904" stroke="#dce3eb"/>')
    for index, (name, _, _, color, shape, dash) in enumerate(series):
        x = 50 + (index % 2) * 435
        yy = 533 + (index // 2) * 32
        svg.append('<path d="M {} {} h 32" stroke="{}" stroke-width="3" {} />'.format(
            x, yy-5, color, 'stroke-dasharray="{}"'.format(dash) if dash else ""))
        svg.append(marker(shape, x+16, yy-5, color))
        label(x+43, yy, name, 15)
    # label(36, 614, "Configurations (8 → 12): SharPer 2×4 → 3×4; PBFT 7 → 10; proposed 4 L1 + 4 L2 → 4 L1 + 8 L2.", 13, 'fill="#58677a"')
    # label(36, 636, "Values from the c100 summary files. L2 execution ends at label; end-to-end ends at final commit.", 13, 'fill="#58677a"')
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
