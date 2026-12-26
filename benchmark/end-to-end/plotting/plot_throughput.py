"""Plot committed workflow throughput for scenarios up to 28 nodes."""

import argparse
from pathlib import Path

from plot_latency import DEFAULT_RECORDS, HERE, MAX_NODES, draw, load_summaries


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--records", type=Path, default=DEFAULT_RECORDS)
    parser.add_argument("--output", type=Path, default=HERE / "committed_throughput.svg")
    args = parser.parse_args()
    summaries = load_summaries(args.records, metric="throughput", max_nodes=MAX_NODES)
    args.output.write_text(draw(summaries, metric="throughput"), encoding="utf-8")
    print("Wrote {}".format(args.output))


if __name__ == "__main__":
    main()
