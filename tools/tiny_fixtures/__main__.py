"""Package execution shim for `python -m tools.tiny_fixtures`."""

from __future__ import annotations

from .cli import main

if __name__ == "__main__":
    raise SystemExit(main())
