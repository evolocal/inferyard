"""Run a local test batch with one disposable Go build cache."""

from __future__ import annotations

import os
import signal
import subprocess
import sys
import tempfile
from collections.abc import Iterator
from contextlib import contextmanager
from types import FrameType


@contextmanager
def batch_environment() -> Iterator[dict[str, str]]:
    env = os.environ.copy()
    inherited = env.get("INFERYARD_BATCH_GOCACHE")
    if inherited:
        env["GOCACHE"] = inherited
        yield env
    elif env.get("CI", "").lower() in {"true", "1"}:
        yield env
    else:
        with tempfile.TemporaryDirectory(prefix="inferyard-go-cache-") as cache:
            env["GOCACHE"] = env["INFERYARD_BATCH_GOCACHE"] = cache
            yield env


def main(command: list[str]) -> int:
    if command[:1] == ["--"]:
        command = command[1:]
    if not command:
        print("Usage: mise run test:batch -- COMMAND [ARGS...]", file=sys.stderr)
        return 2
    with batch_environment() as env:
        with subprocess.Popen(command, env=env) as child:
            def stop(signum: int, _: FrameType | None) -> None:
                child.send_signal(signum)

            signal.signal(signal.SIGTERM, stop)
            try:
                status = child.wait()
            except KeyboardInterrupt:
                child.terminate()
                return 130
            return status if status >= 0 else 128 - status


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
