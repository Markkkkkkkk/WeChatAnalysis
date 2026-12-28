#!/usr/bin/env python3
"""
Persistent JSONL OCR worker using RapidOCR (PP-OCRv4 ONNX) with multi-process CPU pool.
Zero GPU VRAM usage; automatically classifies images into text-rich ([OCR] ...) vs visual/no-text
(needs_vision=true for downstream VLM understanding).

Protocol:
  Single: {"path": "C:/.../img.png", "orig_name": "..."}
  Batch:  {"items": [{"path": "...", "orig_name": "..."}, ...]}
"""

import argparse
import json
import os
import re
import sys
import traceback
from concurrent.futures import ProcessPoolExecutor

_OCR_ENGINE = None
_NON_WS_RE = re.compile(r"\S")


def _init_worker(threads_per_worker: int):
    global _OCR_ENGINE
    # Suppress any stray stdout inside worker processes
    sys.stdout = sys.stderr
    from rapidocr_onnxruntime import RapidOCR

    _OCR_ENGINE = RapidOCR(
        intra_op_num_threads=threads_per_worker,
        inter_op_num_threads=1,
        use_cls=False,
    )


def _ocr_one(path: str):
    try:
        import numpy as np
        from PIL import Image

        with Image.open(path) as im:
            im = im.convert("RGB")
            max_side = 1280
            if max(im.size) > max_side:
                im.thumbnail((max_side, max_side), Image.Resampling.BILINEAR)
            arr = np.asarray(im)

        res, _ = _OCR_ENGINE(arr)
        lines = []
        for item in res or []:
            if len(item) >= 3 and item[2] >= 0.55:
                txt = str(item[1]).strip()
                if txt:
                    lines.append(txt)

        joined = " ".join(lines).strip()
        char_count = len(_NON_WS_RE.findall(joined))
        has_text = (char_count >= 12) or (len(lines) >= 2 and char_count >= 8)

        if has_text:
            # Truncate extremely long OCR blobs cleanly while preserving key info
            if len(joined) > 1500:
                joined = joined[:1500] + "..."
            return {
                "ok": True,
                "text": "[OCR] " + joined,
                "has_text": True,
                "needs_vision": False,
                "char_count": char_count,
                "provider": "rapidocr",
            }
        else:
            return {
                "ok": True,
                "text": "",
                "short_ocr": joined[:120] if char_count >= 2 else "",
                "has_text": False,
                "needs_vision": True,
                "char_count": char_count,
                "provider": "rapidocr",
            }
    except Exception as exc:
        return {
            "ok": False,
            "error": f"{exc}",
            "trace": traceback.format_exc(limit=2),
        }


def main():
    proto_out = sys.stdout
    sys.stdout = sys.stderr

    parser = argparse.ArgumentParser()
    parser.add_argument("--workers", type=int, default=4)
    parser.add_argument("--threads", type=int, default=2)
    args = parser.parse_args()

    workers = max(1, min(args.workers, os.cpu_count() or 4))
    threads = max(1, args.threads)
    print(f"[ocr_worker] starting RapidOCR pool (workers={workers}, threads/worker={threads})...", file=sys.stderr, flush=True)

    with ProcessPoolExecutor(
        max_workers=workers,
        initializer=_init_worker,
        initargs=(threads,),
    ) as pool:
        # Warm up workers
        print("[ocr_worker] ready.", file=sys.stderr, flush=True)
        for raw_line in sys.stdin:
            line = raw_line.strip()
            if not line:
                continue
            try:
                req = json.loads(line)
                if "items" in req and isinstance(req["items"], list):
                    paths = [it["path"] for it in req["items"]]
                    results = list(pool.map(_ocr_one, paths))
                    out = {"ok": True, "results": results}
                else:
                    out = _ocr_one(req["path"])
            except Exception as exc:
                out = {"ok": False, "error": f"{exc}", "trace": traceback.format_exc(limit=2)}
            proto_out.write(json.dumps(out, ensure_ascii=False) + "\n")
            proto_out.flush()


if __name__ == "__main__":
    main()
