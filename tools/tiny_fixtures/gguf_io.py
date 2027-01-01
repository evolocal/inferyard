"""Streaming GGUF v3, safetensors, and ggml quantization codecs for tiny fixtures."""

from __future__ import annotations

import json
import os
import struct
from collections.abc import Callable, Iterable, Iterator, Sequence
from dataclasses import dataclass
from pathlib import Path
from typing import BinaryIO, TypedDict

import numpy as np

type ScalarMeta = int | float | bool | str
type MetaValue = ScalarMeta | list[int] | list[float] | list[bool] | list[str]
type StreamWriter = Callable[[BinaryIO], None]


class SafetensorsTensorMeta(TypedDict):
    dtype: str
    shape: list[int]
    data_offsets: list[int]

GGUF_MAGIC = b"GGUF"
GGUF_VERSION = 3
GGUF_DEFAULT_ALIGNMENT = 32

GGUF_TYPE_UINT8 = 0
GGUF_TYPE_INT8 = 1
GGUF_TYPE_UINT16 = 2
GGUF_TYPE_INT16 = 3
GGUF_TYPE_UINT32 = 4
GGUF_TYPE_INT32 = 5
GGUF_TYPE_FLOAT32 = 6
GGUF_TYPE_BOOL = 7
GGUF_TYPE_STRING = 8
GGUF_TYPE_ARRAY = 9
GGUF_TYPE_UINT64 = 10
GGUF_TYPE_INT64 = 11
GGUF_TYPE_FLOAT64 = 12

_SCALAR_STRUCTS: dict[int, str] = {
    GGUF_TYPE_UINT8: "<B",
    GGUF_TYPE_INT8: "<b",
    GGUF_TYPE_UINT16: "<H",
    GGUF_TYPE_INT16: "<h",
    GGUF_TYPE_UINT32: "<I",
    GGUF_TYPE_INT32: "<i",
    GGUF_TYPE_FLOAT32: "<f",
    GGUF_TYPE_BOOL: "<?",
    GGUF_TYPE_UINT64: "<Q",
    GGUF_TYPE_INT64: "<q",
    GGUF_TYPE_FLOAT64: "<d",
}

GGML_F32 = 0
GGML_F16 = 1
GGML_Q4_0 = 2
GGML_Q8_0 = 8
GGML_BF16 = 30

GGML_TYPE_TRAITS: dict[int, tuple[str, int, int]] = {
    0: ("F32", 1, 4),
    1: ("F16", 1, 2),
    2: ("Q4_0", 32, 18),
    3: ("Q4_1", 32, 20),
    6: ("Q5_0", 32, 22),
    7: ("Q5_1", 32, 24),
    8: ("Q8_0", 32, 34),
    9: ("Q8_1", 32, 36),
    10: ("Q2_K", 256, 84),
    11: ("Q3_K", 256, 110),
    12: ("Q4_K", 256, 144),
    13: ("Q5_K", 256, 176),
    14: ("Q6_K", 256, 210),
    15: ("Q8_K", 256, 292),
    16: ("IQ2_XXS", 256, 66),
    17: ("IQ2_XS", 256, 74),
    18: ("IQ3_XXS", 256, 98),
    19: ("IQ1_S", 256, 50),
    20: ("IQ4_NL", 32, 18),
    21: ("IQ3_S", 256, 110),
    22: ("IQ2_S", 256, 82),
    23: ("IQ4_XS", 256, 136),
    24: ("I8", 1, 1),
    25: ("I16", 1, 2),
    26: ("I32", 1, 4),
    27: ("I64", 1, 8),
    28: ("F64", 1, 8),
    29: ("IQ1_M", 256, 56),
    30: ("BF16", 1, 2),
    39: ("MXFP4", 32, 17),
    40: ("NVFP4", 64, 36),
    41: ("Q1_0", 128, 18),
    42: ("Q2_0", 64, 18),
    43: ("F8_E4M3", 1, 1),
    142: ("PQ2_0", 128, 34),
}

QUANT_NAME_TO_GGML: dict[str, int] = {
    "f32": GGML_F32,
    "f16": GGML_F16,
    "bf16": GGML_BF16,
    "q8_0": GGML_Q8_0,
    "q4_0": GGML_Q4_0,
}


@dataclass(frozen=True)
class GGUFMetaEntry:
    value_type: int
    value: MetaValue
    elem_type: int | None = None


@dataclass(frozen=True)
class GGUFTensorInfo:
    name: str
    dims: tuple[int, ...]
    qtype: int
    offset: int
    nbytes: int


def ggml_row_bytes(qtype: int, cols: int) -> int:
    traits = GGML_TYPE_TRAITS.get(qtype)
    if traits is None:
        raise ValueError(f"unsupported ggml tensor type id: {qtype}")
    _, block_elems, block_bytes = traits
    if cols < 0 or cols % block_elems != 0:
        raise ValueError(f"columns {cols} not divisible by block size {block_elems} for {traits[0]}")
    return (cols // block_elems) * block_bytes


def ggml_tensor_bytes(qtype: int, dims: Sequence[int]) -> int:
    if not dims:
        return 0
    row_b = ggml_row_bytes(qtype, int(dims[0]))
    rows = 1
    for dim in dims[1:]:
        rows *= int(dim)
    return row_b * rows


def align_up(offset: int, alignment: int) -> int:
    rem = offset % alignment
    return offset if rem == 0 else offset + (alignment - rem)


def encode_bf16(arr: np.ndarray) -> bytes:
    f32 = np.ascontiguousarray(arr, dtype=np.float32)
    u32 = f32.view(np.uint32)
    rounding_bias = np.uint32(0x7FFF) + ((u32 >> np.uint32(16)) & np.uint32(1))
    bf16 = ((u32 + rounding_bias) >> np.uint32(16)).astype("<u2")
    return bf16.tobytes()


def decode_bf16(raw: bytes, shape: tuple[int, ...]) -> np.ndarray:
    u16 = np.frombuffer(raw, dtype="<u2")
    u32 = u16.astype(np.uint32) << np.uint32(16)
    return u32.view(np.float32).reshape(shape).copy()


def encode_q8_0(arr: np.ndarray) -> bytes:
    f32 = np.ascontiguousarray(arr, dtype=np.float32)
    if f32.shape[-1] % 32 != 0:
        raise ValueError(f"Q8_0 requires inner dim divisible by 32, got {f32.shape}")
    blocks = f32.reshape(-1, 32)
    amax = np.max(np.abs(blocks), axis=1)
    scales_f32 = np.where(amax > 0.0, amax / 127.0, 0.0).astype(np.float32)
    scales_f16 = scales_f32.astype("<f2")
    inv = np.where(scales_f16.astype(np.float32) != 0.0, 1.0 / scales_f16.astype(np.float32), 0.0)
    q = np.clip(np.rint(blocks * inv[:, None]), -127, 127).astype(np.int8)
    out = np.empty((blocks.shape[0], 34), dtype=np.uint8)
    out[:, :2] = scales_f16.view(np.uint8).reshape(-1, 2)
    out[:, 2:] = q.view(np.uint8)
    return out.tobytes()


def dequant_q8_0(raw: bytes, shape: tuple[int, ...]) -> np.ndarray:
    blocks = np.frombuffer(raw, dtype=np.uint8).reshape(-1, 34)
    scales = blocks[:, :2].copy().view("<f2").astype(np.float32)
    qs = blocks[:, 2:].view(np.int8).astype(np.float32)
    return (qs * scales).reshape(shape)


def encode_q4_0(arr: np.ndarray) -> bytes:
    f32 = np.ascontiguousarray(arr, dtype=np.float32)
    if f32.shape[-1] % 32 != 0:
        raise ValueError(f"Q4_0 requires inner dim divisible by 32, got {f32.shape}")
    blocks = f32.reshape(-1, 32)
    abs_idx = np.argmax(np.abs(blocks), axis=1)
    signed_max = blocks[np.arange(blocks.shape[0]), abs_idx]
    scales_f16 = (signed_max / -8.0).astype("<f2")
    scales_f32 = scales_f16.astype(np.float32)
    inv = np.where(scales_f32 != 0.0, 1.0 / scales_f32, 0.0)
    q = np.clip(np.floor(blocks * inv[:, None] + 8.5), 0, 15).astype(np.uint8)
    packed = q[:, :16] | (q[:, 16:] << np.uint8(4))
    out = np.empty((blocks.shape[0], 18), dtype=np.uint8)
    out[:, :2] = scales_f16.view(np.uint8).reshape(-1, 2)
    out[:, 2:] = packed
    return out.tobytes()


def dequant_q4_0(raw: bytes, shape: tuple[int, ...]) -> np.ndarray:
    blocks = np.frombuffer(raw, dtype=np.uint8).reshape(-1, 18)
    scales = blocks[:, :2].copy().view("<f2").astype(np.float32)
    qs = blocks[:, 2:]
    lo = (qs & np.uint8(0x0F)).astype(np.float32) - 8.0
    hi = (qs >> np.uint8(4)).astype(np.float32) - 8.0
    vals = np.concatenate([lo, hi], axis=1) * scales
    return vals.reshape(shape)


def encode_tensor(arr: np.ndarray, qtype: int) -> bytes:
    if qtype == GGML_F32:
        return np.ascontiguousarray(arr, dtype="<f4").tobytes()
    if qtype == GGML_F16:
        return np.ascontiguousarray(arr, dtype="<f2").tobytes()
    if qtype == GGML_BF16:
        return encode_bf16(arr)
    if qtype == GGML_Q8_0:
        return encode_q8_0(arr)
    if qtype == GGML_Q4_0:
        return encode_q4_0(arr)
    raise ValueError(f"encoder does not support ggml type {qtype}")


def _read_exact(fh: BinaryIO, n: int) -> bytes:
    buf = fh.read(n)
    if len(buf) != n:
        raise EOFError(f"unexpected EOF: wanted {n} bytes, got {len(buf)}")
    return buf


def _read_str(fh: BinaryIO) -> str:
    (length,) = struct.unpack("<Q", _read_exact(fh, 8))
    return _read_exact(fh, length).decode("utf-8")


def _read_meta_value(fh: BinaryIO, vtype: int) -> tuple[MetaValue, int | None]:
    if vtype in _SCALAR_STRUCTS:
        fmt = _SCALAR_STRUCTS[vtype]
        val: ScalarMeta = struct.unpack(fmt, _read_exact(fh, struct.calcsize(fmt)))[0]
        return val, None
    if vtype == GGUF_TYPE_STRING:
        return _read_str(fh), None
    if vtype == GGUF_TYPE_ARRAY:
        elem_type, count = struct.unpack("<IQ", _read_exact(fh, 12))
        if elem_type in _SCALAR_STRUCTS:
            fmt = _SCALAR_STRUCTS[elem_type]
            size = struct.calcsize(fmt)
            raw = _read_exact(fh, size * count)
            vals = [row[0] for row in struct.iter_unpack(fmt, raw)]
            return vals, elem_type
        if elem_type == GGUF_TYPE_STRING:
            return [_read_str(fh) for _ in range(count)], elem_type
        raise ValueError(f"unsupported GGUF array element type: {elem_type}")
    raise ValueError(f"unsupported GGUF metadata type: {vtype}")


def _write_str(out: bytearray, text: str) -> None:
    raw = text.encode("utf-8")
    out.extend(struct.pack("<Q", len(raw)))
    out.extend(raw)


def _write_meta_entry(out: bytearray, entry: GGUFMetaEntry) -> None:
    vtype = entry.value_type
    out.extend(struct.pack("<I", vtype))
    if vtype in _SCALAR_STRUCTS:
        out.extend(struct.pack(_SCALAR_STRUCTS[vtype], entry.value))
        return
    if vtype == GGUF_TYPE_STRING:
        _write_str(out, str(entry.value))
        return
    if vtype == GGUF_TYPE_ARRAY:
        elem_type = entry.elem_type
        if elem_type is None or not isinstance(entry.value, list):
            raise ValueError("GGUF array metadata requires elem_type and list value")
        items = entry.value
        out.extend(struct.pack("<IQ", elem_type, len(items)))
        if elem_type in _SCALAR_STRUCTS:
            fmt = _SCALAR_STRUCTS[elem_type]
            for item in items:
                out.extend(struct.pack(fmt, item))
            return
        if elem_type == GGUF_TYPE_STRING:
            for item in items:
                _write_str(out, str(item))
            return
        raise ValueError(f"unsupported GGUF array element type: {elem_type}")
    raise ValueError(f"unsupported GGUF metadata type: {vtype}")


class GGUFReader:
    """Streaming reader for GGUF v3 headers, metadata, and raw tensor byte slices."""

    def __init__(self, path: Path) -> None:
        self.path = path
        self.metadata: dict[str, GGUFMetaEntry] = {}
        self.tensors: list[GGUFTensorInfo] = []
        self.tensor_map: dict[str, GGUFTensorInfo] = {}
        self.alignment = GGUF_DEFAULT_ALIGNMENT
        self.data_offset = 0
        self.file_size = path.stat().st_size
        self._parse()

    def _parse(self) -> None:
        with self.path.open("rb") as fh:
            magic, version, tensor_count, kv_count = struct.unpack("<4sIQQ", _read_exact(fh, 24))
            if magic != GGUF_MAGIC or version != GGUF_VERSION:
                raise ValueError(f"{self.path}: expected GGUF v3, got magic={magic!r} version={version}")
            for _ in range(kv_count):
                key = _read_str(fh)
                (vtype,) = struct.unpack("<I", _read_exact(fh, 4))
                val, elem_type = _read_meta_value(fh, vtype)
                self.metadata[key] = GGUFMetaEntry(vtype, val, elem_type)
            for _ in range(tensor_count):
                name = _read_str(fh)
                (ndims,) = struct.unpack("<I", _read_exact(fh, 4))
                dims = struct.unpack(f"<{ndims}Q", _read_exact(fh, 8 * ndims))
                qtype, offset = struct.unpack("<IQ", _read_exact(fh, 12))
                nbytes = ggml_tensor_bytes(qtype, dims)
                info = GGUFTensorInfo(name=name, dims=tuple(int(d) for d in dims), qtype=qtype, offset=offset, nbytes=nbytes)
                self.tensors.append(info)
                self.tensor_map[name] = info
            align_entry = self.metadata.get("general.alignment")
            if align_entry is not None and isinstance(align_entry.value, int) and align_entry.value > 0:
                self.alignment = align_entry.value
            self.data_offset = align_up(fh.tell(), self.alignment)

    def get(self, key: str, default: MetaValue | None = None) -> MetaValue | None:
        entry = self.metadata.get(key)
        return default if entry is None else entry.value

    def get_int(self, key: str, default: int = 0) -> int:
        val = self.get(key)
        return int(val) if isinstance(val, (int, float)) and not isinstance(val, bool) else default

    def read_tensor_bytes(self, name: str) -> bytes:
        info = self.tensor_map[name]
        with self.path.open("rb") as fh:
            fh.seek(self.data_offset + info.offset)
            return _read_exact(fh, info.nbytes)

    def iter_tensor_slice(self, info: GGUFTensorInfo, rel_offset: int, length: int, chunk_bytes: int = 1 << 20) -> Iterator[bytes]:
        remaining = length
        with self.path.open("rb") as fh:
            fh.seek(self.data_offset + info.offset + rel_offset)
            while remaining > 0:
                step = min(chunk_bytes, remaining)
                yield _read_exact(fh, step)
                remaining -= step


@dataclass(frozen=True)
class _PlannedTensor:
    name: str
    dims: tuple[int, ...]
    qtype: int
    nbytes: int
    stream_fn: StreamWriter


class GGUFWriter:
    """Two-phase streaming GGUF v3 writer that keeps peak RAM bounded."""

    def __init__(self, alignment: int = GGUF_DEFAULT_ALIGNMENT) -> None:
        self.alignment = alignment
        self._meta: dict[str, GGUFMetaEntry] = {}
        self._tensors: list[_PlannedTensor] = []

    def add_meta(self, key: str, value_type: int, value: MetaValue, elem_type: int | None = None) -> None:
        self._meta[key] = GGUFMetaEntry(value_type, value, elem_type)

    def add_str(self, key: str, value: str) -> None:
        self.add_meta(key, GGUF_TYPE_STRING, value)

    def add_u32(self, key: str, value: int) -> None:
        self.add_meta(key, GGUF_TYPE_UINT32, int(value))

    def add_i32(self, key: str, value: int) -> None:
        self.add_meta(key, GGUF_TYPE_INT32, int(value))

    def add_f32(self, key: str, value: float) -> None:
        self.add_meta(key, GGUF_TYPE_FLOAT32, float(value))

    def add_bool(self, key: str, value: bool) -> None:
        self.add_meta(key, GGUF_TYPE_BOOL, bool(value))

    def add_array(self, key: str, elem_type: int, values: Sequence[int] | Sequence[float] | Sequence[bool] | Sequence[str]) -> None:
        self.add_meta(key, GGUF_TYPE_ARRAY, list(values), elem_type=elem_type)

    def add_tensor_bytes(self, name: str, dims: Sequence[int], qtype: int, payload: bytes) -> None:
        dim_tuple = tuple(int(d) for d in dims)
        expected = ggml_tensor_bytes(qtype, dim_tuple)
        if len(payload) != expected:
            raise ValueError(f"tensor {name} payload size {len(payload)} != expected {expected}")
        self._tensors.append(_PlannedTensor(name, dim_tuple, qtype, expected, lambda fh, b=payload: fh.write(b)))

    def add_tensor_stream(self, name: str, dims: Sequence[int], qtype: int, stream_fn: StreamWriter) -> None:
        dim_tuple = tuple(int(d) for d in dims)
        expected = ggml_tensor_bytes(qtype, dim_tuple)
        self._tensors.append(_PlannedTensor(name, dim_tuple, qtype, expected, stream_fn))

    def write(self, out_path: Path) -> Path:
        out_path.parent.mkdir(parents=True, exist_ok=True)
        header = bytearray()
        header.extend(struct.pack("<4sIQQ", GGUF_MAGIC, GGUF_VERSION, len(self._tensors), len(self._meta)))
        for key, entry in self._meta.items():
            _write_str(header, key)
            _write_meta_entry(header, entry)
        rel_offset = 0
        offsets: list[int] = []
        for tensor in self._tensors:
            offsets.append(rel_offset)
            _write_str(header, tensor.name)
            header.extend(struct.pack("<I", len(tensor.dims)))
            for dim in tensor.dims:
                header.extend(struct.pack("<Q", dim))
            header.extend(struct.pack("<IQ", tensor.qtype, rel_offset))
            rel_offset = align_up(rel_offset + tensor.nbytes, self.alignment)
        data_start = align_up(len(header), self.alignment)
        tmp_path = out_path.with_name(f".{out_path.name}.tmp.{os.getpid()}")
        try:
            with tmp_path.open("wb") as fh:
                fh.write(header)
                if data_start > len(header):
                    fh.write(b"\x00" * (data_start - len(header)))
                for tensor, target_rel in zip(self._tensors, offsets, strict=True):
                    cur = fh.tell() - data_start
                    if cur != target_rel:
                        fh.write(b"\x00" * (target_rel - cur))
                    before = fh.tell()
                    tensor.stream_fn(fh)
                    written = fh.tell() - before
                    if written != tensor.nbytes:
                        raise IOError(f"tensor {tensor.name} wrote {written} bytes, expected {tensor.nbytes}")
            tmp_path.replace(out_path)
        except BaseException:
            tmp_path.unlink(missing_ok=True)
            raise
        return out_path


def write_safetensors(
    out_path: Path,
    specs: Sequence[tuple[str, str, tuple[int, ...], int, StreamWriter]],
    metadata: dict[str, str] | None = None,
) -> Path:
    """Stream tensors into a standard Hugging Face safetensors file."""
    out_path.parent.mkdir(parents=True, exist_ok=True)
    header_obj: dict[str, SafetensorsTensorMeta | dict[str, str]] = {}
    if metadata:
        header_obj["__metadata__"] = dict(metadata)
    offset = 0
    for name, dtype, shape, nbytes, _ in specs:
        header_obj[name] = {"dtype": dtype, "shape": list(shape), "data_offsets": [offset, offset + nbytes]}
        offset += nbytes
    header_raw = json.dumps(header_obj, separators=(",", ":")).encode("utf-8")
    pad = (8 - (len(header_raw) % 8)) % 8
    header_raw += b" " * pad
    tmp_path = out_path.with_name(f".{out_path.name}.tmp.{os.getpid()}")
    try:
        with tmp_path.open("wb") as fh:
            fh.write(struct.pack("<Q", len(header_raw)))
            fh.write(header_raw)
            for name, _, _, nbytes, writer_fn in specs:
                before = fh.tell()
                writer_fn(fh)
                if fh.tell() - before != nbytes:
                    raise IOError(f"safetensors {name} wrote {fh.tell() - before} bytes, expected {nbytes}")
        tmp_path.replace(out_path)
    except BaseException:
        tmp_path.unlink(missing_ok=True)
        raise
    return out_path


def read_safetensors_header(path: Path) -> dict[str, SafetensorsTensorMeta]:
    with path.open("rb") as fh:
        raw = _read_exact(fh, struct.unpack("<Q", _read_exact(fh, 8))[0])
    parsed = json.loads(raw.decode("utf-8"))
    if not isinstance(parsed, dict):
        raise ValueError(f"{path}: safetensors header must be a JSON object")
    out: dict[str, SafetensorsTensorMeta] = {}
    for k, v in parsed.items():
        if k != "__metadata__" and isinstance(v, dict):
            out[str(k)] = {"dtype": str(v["dtype"]), "shape": [int(x) for x in v["shape"]], "data_offsets": [int(x) for x in v["data_offsets"]]}
    return out


def iter_chunked_rows(total_rows: int, chunk_rows: int, row_fn: Callable[[int], bytes]) -> Iterable[bytes]:
    remaining = total_rows
    while remaining > 0:
        count = min(chunk_rows, remaining)
        yield row_fn(count)
        remaining -= count
