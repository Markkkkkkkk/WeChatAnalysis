#!/usr/bin/env python3
"""
Persistent JSONL ASR worker using Alibaba FunASR.
Supports three modes for GTX 1650 (4GB VRAM) and above:
  - paraformer : Highest Chinese text accuracy (paraformer-zh + fsmn-vad + ct-punc)
  - sensevoice : Fast Chinese/multilingual + Emotion & Audio Event recognition (iic/SenseVoiceSmall)
  - hybrid     : Best of both — Paraformer-zh text + SenseVoiceSmall emotion/events (~3.0GB VRAM)

Protocol (backward-compatible):
  Single request: {"path": "C:/.../audio.wav", "orig_name": "..."}
  Single reply:   {"ok": true, "text": "...", "emotion": "...", "events": [...]}

  Batch request:  {"items": [{"path": "...", "orig_name": "..."}, ...]}
  Batch reply:    {"ok": true, "results": [{"ok": true, "text": "...", ...}, ...]}
"""

import argparse
import json
import os
import re
import sys
import traceback

TAG_RE = re.compile(r"<\|([^|]+)\|>")

EMOTION_MAP = {
    "HAPPY": "开心",
    "SAD": "难过",
    "ANGRY": "生气",
    "NEUTRAL": "平静",
    "FEARFUL": "担忧",
    "DISGUSTED": "厌恶",
    "SURPRISED": "惊讶",
}

EVENT_MAP = {
    "Laughter": "笑声",
    "Cry": "哭泣",
    "Applause": "掌声",
    "Cough": "咳嗽",
    "Sneeze": "打喷嚏",
    "BGM": "背景音乐",
}


def parse_sensevoice_output(raw_text: str):
    tags = TAG_RE.findall(raw_text or "")
    clean = TAG_RE.sub("", raw_text or "").strip()
    emotion = ""
    events = []
    for tag in tags:
        if tag in EMOTION_MAP:
            emotion = EMOTION_MAP[tag]
        elif tag in EVENT_MAP and EVENT_MAP[tag] not in events:
            events.append(EVENT_MAP[tag])
    return clean, emotion, events


def format_with_tags(text: str, emotion: str, events: list) -> str:
    prefix_parts = []
    if emotion:
        prefix_parts.append(f"情绪:{emotion}")
    if events:
        prefix_parts.append("事件:" + "/".join(events))
    if prefix_parts:
        prefix = "[" + " | ".join(prefix_parts) + "] "
        return (prefix + (text or "(无语音内容)")).strip()
    return (text or "").strip()


def resolve_device(device: str) -> str:
    import torch

    if device in ("auto", "cuda"):
        return "cuda:0" if torch.cuda.is_available() else "cpu"
    return device


def load_models(mode: str, model_name: str, emotion_model: str, device: str):
    from funasr import AutoModel

    dev = resolve_device(device)
    para_model = None
    sv_model = None

    if mode in ("paraformer", "hybrid"):
        print(f"[funasr_worker] loading {model_name} (VAD+Punc) on {dev}...", file=sys.stderr, flush=True)
        para_model = AutoModel(
            model=model_name,
            vad_model="fsmn-vad",
            punc_model="ct-punc",
            device=dev,
            disable_update=True,
            disable_pbar=True,
        )
    if mode in ("sensevoice", "hybrid"):
        # In hybrid mode, Paraformer already runs VAD for full text; SenseVoiceSmall only tags
        # emotion/events so omitting duplicate fsmn-vad saves ~200MB VRAM and cuts latency.
        sv_kwargs = {
            "model": emotion_model,
            "device": dev,
            "disable_update": True,
            "disable_pbar": True,
        }
        if mode == "sensevoice":
            sv_kwargs["vad_model"] = "fsmn-vad"
        print(f"[funasr_worker] loading {emotion_model} on {dev} (mode={mode})...", file=sys.stderr, flush=True)
        sv_model = AutoModel(**sv_kwargs)
    print(f"[funasr_worker] ready (mode={mode}, device={dev}).", file=sys.stderr, flush=True)
    return para_model, sv_model, dev


def prepare_sv_input(audio_path: str, max_sec: float = 28.0):
    """Cap audio length for no-VAD SenseVoiceSmall to prevent VRAM spikes on long videos."""
    try:
        import soundfile as sf

        info = sf.info(audio_path)
        if info.frames > 0 and info.samplerate > 0 and (info.frames / info.samplerate) > max_sec:
            max_frames = int(max_sec * info.samplerate)
            data, _ = sf.read(audio_path, frames=max_frames, dtype="float32", always_2d=False)
            if data.ndim > 1:
                data = data.mean(axis=1)
            return data
    except Exception:
        pass
    return audio_path


def extract_text(res) -> str:
    if isinstance(res, list) and len(res) > 0:
        return " ".join(
            str(item.get("text", "")).strip()
            for item in res
            if isinstance(item, dict) and item.get("text")
        ).strip()
    return ""


def process_one(audio_path: str, para_model, sv_model, mode: str, dev: str, batch_size_s: int):
    import torch

    raw_text = ""
    emotion = ""
    events = []

    with torch.inference_mode():
        if para_model is not None:
            res_p = para_model.generate(input=audio_path, batch_size_s=batch_size_s, disable_pbar=True)
            raw_text = extract_text(res_p)

        if sv_model is not None:
            sv_in = prepare_sv_input(audio_path) if mode == "hybrid" else audio_path
            res_sv = sv_model.generate(
                input=sv_in,
                language="auto",
                use_itn=True,
                batch_size_s=batch_size_s,
                disable_pbar=True,
            )
            sv_raw = extract_text(res_sv)
            sv_clean, emotion, events = parse_sensevoice_output(sv_raw)
            if not raw_text:
                raw_text = sv_clean

    final_text = format_with_tags(raw_text, emotion, events) if sv_model is not None else raw_text
    return {
        "ok": True,
        "text": final_text,
        "raw_text": raw_text,
        "emotion": emotion,
        "events": events,
        "provider": "funasr",
        "mode": mode,
        "device": dev,
    }


def process_batch(items: list, para_model, sv_model, mode: str, dev: str, batch_size_s: int):
    import torch

    paths = [it["path"] for it in items]
    n = len(paths)
    if n == 0:
        return []
    if n == 1:
        try:
            return [process_one(paths[0], para_model, sv_model, mode, dev, batch_size_s)]
        except Exception as exc:
            return [{"ok": False, "error": f"{exc}", "trace": traceback.format_exc(limit=3)}]

    try:
        para_texts = [""] * n
        sv_raws = [""] * n
        with torch.inference_mode():
            if para_model is not None:
                res_p = para_model.generate(input=paths, batch_size_s=batch_size_s, disable_pbar=True)
                if isinstance(res_p, list) and len(res_p) == n:
                    for i, item in enumerate(res_p):
                        if isinstance(item, dict):
                            para_texts[i] = str(item.get("text", "")).strip()
                else:
                    raise RuntimeError(f"paraformer batch size mismatch: expected {n}, got {len(res_p) if isinstance(res_p, list) else -1}")

            if sv_model is not None:
                sv_inputs = [prepare_sv_input(p) if mode == "hybrid" else p for p in paths]
                # Only batch sv_model when all inputs are file paths (mixed numpy+str can fail in some funasr versions)
                if all(isinstance(x, str) for x in sv_inputs):
                    res_sv = sv_model.generate(
                        input=sv_inputs,
                        language="auto",
                        use_itn=True,
                        batch_size_s=batch_size_s,
                        disable_pbar=True,
                    )
                    if isinstance(res_sv, list) and len(res_sv) == n:
                        for i, item in enumerate(res_sv):
                            if isinstance(item, dict):
                                sv_raws[i] = str(item.get("text", "")).strip()
                    else:
                        raise RuntimeError(f"sensevoice batch size mismatch: expected {n}, got {len(res_sv) if isinstance(res_sv, list) else -1}")
                else:
                    for i, sv_in in enumerate(sv_inputs):
                        res_sv = sv_model.generate(
                            input=sv_in,
                            language="auto",
                            use_itn=True,
                            batch_size_s=batch_size_s,
                            disable_pbar=True,
                        )
                        sv_raws[i] = extract_text(res_sv)

        results = []
        for i in range(n):
            raw_text = para_texts[i]
            emotion = ""
            events = []
            if sv_model is not None:
                sv_clean, emotion, events = parse_sensevoice_output(sv_raws[i])
                if not raw_text:
                    raw_text = sv_clean
            final_text = format_with_tags(raw_text, emotion, events) if sv_model is not None else raw_text
            results.append({
                "ok": True,
                "text": final_text,
                "raw_text": raw_text,
                "emotion": emotion,
                "events": events,
                "provider": "funasr",
                "mode": mode,
                "device": dev,
            })
        return results
    except Exception as batch_exc:
        print(f"[funasr_worker] batch fallback to single-item ({batch_exc})", file=sys.stderr, flush=True)
        results = []
        for p in paths:
            try:
                results.append(process_one(p, para_model, sv_model, mode, dev, batch_size_s))
            except Exception as exc:
                results.append({"ok": False, "error": f"{exc}", "trace": traceback.format_exc(limit=3)})
        return results


def main():
    # Redirect library stdout spam (e.g. FunASR's "Notice: ffmpeg is not installed") to stderr
    # while keeping the original stdout dedicated exclusively to JSONL protocol replies.
    proto_out = sys.stdout
    sys.stdout = sys.stderr

    parser = argparse.ArgumentParser()
    parser.add_argument("--model", default="paraformer-zh")
    parser.add_argument("--mode", default="hybrid", choices=["paraformer", "sensevoice", "hybrid"])
    parser.add_argument("--emotion-model", default="iic/SenseVoiceSmall")
    parser.add_argument("--device", default="cuda")
    parser.add_argument("--batch-size-s", type=int, default=300)
    args = parser.parse_args()

    para_model, sv_model, dev = load_models(args.mode, args.model, args.emotion_model, args.device)

    for raw_line in sys.stdin:
        line = raw_line.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
            if "items" in req and isinstance(req["items"], list):
                res_list = process_batch(req["items"], para_model, sv_model, args.mode, dev, args.batch_size_s)
                out = {"ok": True, "results": res_list}
            else:
                out = process_one(req["path"], para_model, sv_model, args.mode, dev, args.batch_size_s)
        except Exception as exc:
            out = {
                "ok": False,
                "error": f"{exc}",
                "trace": traceback.format_exc(limit=3),
            }
        proto_out.write(json.dumps(out, ensure_ascii=False) + "\n")
        proto_out.flush()


if __name__ == "__main__":
    main()
