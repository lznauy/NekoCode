"""Run the paired 12/24-call compose evaluation using the configured NEKO_EVAL_MODEL."""

import os
from pathlib import Path
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[2]


def main():
    if not os.environ.get("NEKO_EVAL_MODEL"):
        sys.exit("Set NEKO_EVAL_MODEL to a configured model alias.")
    with tempfile.TemporaryDirectory() as tempdir:
        binary = Path(tempdir) / "agent-tests"
        subprocess.run(["go", "test", "-c", "-tags", "harness_live", "-o", str(binary), "./agent"],
                       cwd=ROOT, check=True)
        failed = False
        for seed, tasks, first_order in (
            (19829, "short|reconcile|graph", (12, 24)),
            (30461, "reconcile|graph", (24, 12)),
        ):
            for trial in (0, 1):
                caps = first_order if trial == 0 else reversed(first_order)
                for cap in caps:
                    print(f"seed={seed + trial} cap={cap}", flush=True)
                    pattern = f"^TestLiveComposeExposure$/^{trial}-({tasks})-guided$"
                    result = subprocess.run(
                        [str(binary), f"-test.run={pattern}", "-test.v"],
                        cwd=ROOT, env={**os.environ, "NEKO_EVAL_SEED": str(seed),
                                       "NEKO_EVAL_COMPOSE_MAX_CALLS": str(cap)})
                    failed |= result.returncode != 0
        return int(failed)


if __name__ == "__main__":
    sys.exit(main())
