#!/usr/bin/env python3
"""Run the transfer benchmark with one ledger replica SIGKILLed, then restore it."""

from __future__ import annotations

import argparse
import subprocess
import sys


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--n", type=int, default=500, help="unique transfer requests")
    parser.add_argument("--workers", type=int, default=32)
    parser.add_argument("--replica", default="ledger-1")
    args = parser.parse_args()
    if args.n <= 0 or args.workers <= 0:
        parser.error("--n and --workers must be positive")

    stopped = False
    try:
        subprocess.run(["docker", "compose", "kill", "--signal", "SIGKILL", args.replica], check=True)
        stopped = True
        print(f"Running benchmark with {args.replica} SIGKILLed", flush=True)
        subprocess.run([
            sys.executable, "bench.py", "--n", str(args.n), "--workers", str(args.workers),
        ], check=True)
    finally:
        if stopped:
            subprocess.run(["docker", "compose", "start", args.replica], check=True)
            print(f"Restored {args.replica}", flush=True)


if __name__ == "__main__":
    main()
