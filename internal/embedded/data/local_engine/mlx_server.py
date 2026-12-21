"""Operator-started local MLX formal server, standalone on Python 3.12+."""

from __future__ import annotations

import importlib.util
from pathlib import Path

PROTOCOL = "mlx-lm-formal.v1"
DEPENDENCY = Path(__file__).resolve().parent.parent / "engine_fit" / "mlx_server.py"
_spec = importlib.util.spec_from_file_location("inferyard_bundled_mlx_queue", DEPENDENCY)
legacy = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(legacy)

GenerationQueue, Handler, _ThinkingSplitter = legacy.GenerationQueue, legacy.Handler, legacy._ThinkingSplitter
validate_context, validate_request = legacy.validate_context, legacy.validate_formal_request

class MLXBackend(legacy.MLXBackend):
    def __init__(self, model_path: str | Path, max_model_len: int, **kwargs: int | None) -> None:
        super().__init__(model_path, max_model_len=validate_context(max_model_len), **kwargs)

class FormalServer(legacy.DiagnosticServer):
    def __init__(self, address: tuple[str, int], backend: legacy.BackendProtocol, served_model: str, api_key: str | None = None) -> None:
        super().__init__(address, backend, served_model, api_key, formal=True, formal_file=Path(__file__))

def main() -> int: return legacy.run_cli(formal=True, formal_file=Path(__file__), description=__doc__)
if __name__ == "__main__": raise SystemExit(main())
