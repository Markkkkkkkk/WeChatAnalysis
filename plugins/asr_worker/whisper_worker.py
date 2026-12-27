#!/usr/bin/env python3
"""
Persistent JSONL ASR worker using faster-whisper with INT8 quantization for 4GB VRAM GPUs.

Protocol:
  Reads one JSON object per line from stdin:  {"path": "C:/.../audio.wav", "orig_name": "..."}
  Writes one JSON object per line to stdout:  {"ok": true, "text": "..."}
"""

import argparse
import json
import sys
import traceback


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--model", default="medium")
    parser.add_argument("--device", default="cuda")
    parser.add_argument("--compute-type", default="int8_float16")
    args = parser.parse_args()

    from faster_whisper import WhisperModel

    device = args.device
    compute_type = args.compute_type
    if device == "cpu" and compute_type == "int8_float16":
        compute_type = "int8"

    print(
        f"[whisper_worker] loading {args.model} on {device} ({compute_type})...",
        file=sys.stderr,
        flush=True,
    )
    model = WhisperModel(args.model, device=device, compute_type=compute_type)
    print("[whisper_worker] ready.", file=sys.stderr, flush=True)

    for raw_line in sys.stdin:
        line = raw_line.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
            segments, info = model.transcribe(req["path"], language="zh", vad_filter=True)
            text = "".join(seg.text for seg in segments).strip()
            out = {
                "ok": True,
                "text": text,
                "language": getattr(info, "language", "zh"),
                "provider": "faster-whisper",
                "model": args.model,
            }
        except Exception as exc:
            out = {
                "ok": False,
                "error": f"{exc}",
                "trace": traceback.format_exc(limit=3),
            }
        sys.stdout.write(json.dumps(out, ensure_ascii=False) + "\n")
        sys.stdout.flush()


if __name__ == "__main__":
    main()
