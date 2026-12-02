#!/usr/bin/env python3
"""Optional Python helper to stream Maktabati/shamela-vectors Parquet shards
into either a local int8 quantized `.svec` index (for low-RAM VPS without Qdrant)
or into a Qdrant collection compatible with `shamela-engine --hybrid`.

Schema inspected from Hugging Face `Maktabati/shamela-vectors`:
  id (string UUID), vector (float32[768]), text, text_norm, sha256, author,
  title, death_year (int32), language, page ("V02P045" or "2:255"),
  char_start, char_end, file_name, chunk_no, source.
"""

from __future__ import annotations

import argparse
import json
import math
import re
import struct
import sys
import urllib.error
import urllib.request
from pathlib import Path
from typing import Iterable

SVEC_MAGIC = b"SVEC"
SVEC_VERSION = 1
PAGE_RE = re.compile(r"^V(\d+)P(\d+)$", re.IGNORECASE)


def parse_page_ref(book_id: int, page_ref: str) -> tuple[int, int, str]:
    s = (page_ref or "").strip()
    if book_id == 0 or ":" in s:
        parts = s.split(":")
        if len(parts) == 2 and parts[0].isdigit() and parts[1].isdigit():
            surah, ayah = int(parts[0]), int(parts[1])
            return surah, ayah, f"quran:{surah}:{ayah}"
    m = PAGE_RE.match(s)
    if m:
        vol, page = max(1, int(m.group(1))), max(1, int(m.group(2)))
        return vol, page, f"shamela:{book_id}:{vol}:{page}"
    return 1, 1, f"shamela:{book_id}:1:1"


def infer_book_id(file_name: str) -> int:
    # Maktabati/shamela-vectors `file_name` often starts with numeric book ID or folder prefix.
    m = re.search(r"(?:^|/)(\d+)(?:__|\.jsonl|$)", file_name or "")
    return int(m.group(1)) if m else 0


def quantize_int8(vec: list[float]) -> tuple[float, bytes]:
    max_abs = 0.0
    for v in vec:
        if not math.isfinite(v):
            raise ValueError("vector contains non-finite float")
        av = abs(v)
        if av > max_abs:
            max_abs = av
    scale = max_abs / 127.0 if max_abs > 0 else 1.0
    q = bytes(
        struct.pack("b", max(-127, min(127, int(round(v / scale)))))[0]
        for v in vec
    )
    return scale, q


def pack_str16(s: str) -> bytes:
    raw = (s or "").encode("utf-8")[:65535]
    return struct.pack("<H", len(raw)) + raw


def write_svec(out_path: Path, dim: int, rows: Iterable[dict]) -> int:
    rows_list = list(rows)
    out_path.parent.mkdir(parents=True, exist_ok=True)
    with out_path.open("wb") as f:
        f.write(SVEC_MAGIC)
        f.write(struct.pack("<IIQ", SVEC_VERSION, dim, len(rows_list)))
        for row in rows_list:
            book_id = int(row.get("book_id") or infer_book_id(row.get("file_name", "")))
            vol, page, uri = parse_page_ref(book_id, str(row.get("page", "")))
            death_raw = row.get("death_year")
            death = int(death_raw) if death_raw is not None else 0
            if death <= 0 or death >= 90000:
                death = 0
            vec = list(row["vector"])
            if len(vec) != dim:
                raise ValueError(f"dimension mismatch: got {len(vec)}, expected {dim}")
            scale, qbytes = quantize_int8(vec)

            f.write(pack_str16(str(row.get("id", ""))))
            f.write(pack_str16(uri))
            f.write(struct.pack("<iiii", book_id, vol, page, death))
            f.write(pack_str16(str(row.get("title", ""))))
            f.write(pack_str16(str(row.get("author", ""))))
            f.write(struct.pack("<f", scale))
            f.write(qbytes)
    return len(rows_list)


def upsert_qdrant(qdrant_url: str, collection: str, api_key: str, rows: Iterable[dict], batch_size: int = 128) -> int:
    base = qdrant_url.rstrip("/")
    batch: list[dict] = []
    total = 0

    def flush() -> None:
        nonlocal batch, total
        if not batch:
            return
        body = json.dumps({"points": batch}, ensure_ascii=False).encode("utf-8")
        req = urllib.request.Request(
            f"{base}/collections/{collection}/points?wait=true",
            data=body,
            method="PUT",
            headers={
                "Content-Type": "application/json",
                **({"api-key": api_key} if api_key else {}),
            },
        )
        with urllib.request.urlopen(req, timeout=30) as resp:
            if resp.status not in (200, 201):
                raise RuntimeError(f"Qdrant returned HTTP {resp.status}")
        total += len(batch)
        batch = []

    for row in rows:
        book_id = int(row.get("book_id") or infer_book_id(row.get("file_name", "")))
        batch.append({
            "id": str(row["id"]),
            "vector": [float(x) for x in row["vector"]],
            "payload": {
                "book_id": book_id,
                "author": row.get("author", ""),
                "title": row.get("title", ""),
                "death_year": row.get("death_year"),
                "page": row.get("page", ""),
                "text": row.get("text", ""),
                "file_name": row.get("file_name", ""),
                "chunk_no": row.get("chunk_no", 0),
            },
        })
        if len(batch) >= batch_size:
            flush()
    flush()
    return total


def iter_parquet_rows(parquet_files: list[Path], book_ids: set[int] | None, limit: int | None):
    try:
        import pyarrow.parquet as pq
    except ImportError as exc:
        raise SystemExit(
            "pyarrow is required to read Maktabati/shamela-vectors Parquet files: pip install pyarrow"
        ) from exc

    yielded = 0
    for pf in parquet_files:
        table = pq.read_table(pf)
        for row in table.to_pylist():
            bid = infer_book_id(row.get("file_name", ""))
            row["book_id"] = bid
            if book_ids and bid not in book_ids:
                continue
            yield row
            yielded += 1
            if limit and yielded >= limit:
                return


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Repack Maktabati/shamela-vectors Parquet shards into .svec or Qdrant")
    parser.add_argument("parquet", nargs="+", type=Path, help="Input .parquet file(s) from Maktabati/shamela-vectors")
    parser.add_argument("--svec-out", type=Path, help="Output path for local int8 .svec index")
    parser.add_argument("--qdrant-url", help="Qdrant base URL (e.g. http://127.0.0.1:6333)")
    parser.add_argument("--qdrant-collection", default="shamela", help="Qdrant collection name")
    parser.add_argument("--qdrant-api-key", default="", help="Optional Qdrant API key")
    parser.add_argument("--dim", type=int, default=768, help="Embedding dimension (default 768 for multilingual-e5-base)")
    parser.add_argument("--book-ids", help="Comma-separated Shamela book IDs to filter")
    parser.add_argument("--limit", type=int, help="Optional maximum number of chunks to ingest")
    args = parser.parse_args(argv)

    if not args.svec_out and not args.qdrant_url:
        parser.error("specify --svec-out and/or --qdrant-url")

    filter_ids = {int(x.strip()) for x in args.book_ids.split(",") if x.strip()} if args.book_ids else None
    rows = list(iter_parquet_rows(args.parquet, filter_ids, args.limit))

    if args.svec_out:
        n = write_svec(args.svec_out, args.dim, rows)
        print(f"wrote {n} int8 vectors to {args.svec_out}")
    if args.qdrant_url:
        n = upsert_qdrant(args.qdrant_url, args.qdrant_collection, args.qdrant_api_key, rows)
        print(f"upserted {n} vectors to {args.qdrant_url}/collections/{args.qdrant_collection}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
