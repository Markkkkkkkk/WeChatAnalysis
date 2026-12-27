#!/usr/bin/env python3
"""
Persistent JSONL ASR worker using Alibaba FunASR.
Supports three modes for GTX 1650 (4GB VRAM) and above:
  - paraformer : Highest Chinese text accuracy (paraformer-zh + fsmn-vad + ct-punc)
  - sensevoice : Fast Chinese/multilingual + Emotion & Audio Event recognition (iic/SenseVoiceSmall)
  - hybrid     : Best of both — Paraformer-zh text + SenseVoiceSmall emotion/events (~2.5GB VRAM)

Protocol:
  Reads one JSON object per line from stdin:  {"path": "C:/.../audio.wav", "orig_name": "..."}
  Writes one JSON object per line to stdout:  {"ok": true, "text": "...", "emotion": "...", "events": [...]}
"""

import argparse
import json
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
    if emotion and emotion != "平静":
        prefix_parts.append(f"情绪:{emotion}")
    elif emotion:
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
        )
    if mode in ("sensevoice", "hybrid"):
        print(f"[funasr_worker] loading {emotion_model} on {dev}...", file=sys.stderr, flush=True)
        sv_model = AutoModel(
            model=emotion_model,
            vad_model="fsmn-vad",
            device=dev,
            disable_update=True,
        )
    print(f"[funasr_worker] ready (mode={mode}, device={dev}).", file=sys.stderr, flush=True)
    return para_model, sv_model, dev


def extract_text(res) -> str:
    if isinstance(res, list) and len(res) > 0:
        return " ".join(
            str(item.get("text", "")).strip()
            for item in res
            if isinstance(item, dict) and item.get("text")
        ).strip()
    return ""


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--model", default="paraformer-zh")
    parser.add_argument("--mode", default="hybrid", choices=["paraformer", "sensevoice", "hybrid"])
    parser.add_argument("--emotion-model", default="iic/SenseVoiceSmall")
    parser.add_argument("--device", default="cuda")
    parser.add_argument("--batch-size-s", type=int, default=60)
    args = parser.parse_args()

    para_model, sv_model, dev = load_models(args.mode, args.model, args.emotion_model, args.device)

    for raw_line in sys.stdin:
        line = raw_line.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
            audio_path = req["path"]
            raw_text = ""
            emotion = ""
            events = []

            if para_model is not None:
                res_p = para_model.generate(input=audio_path, batch_size_s=args.batch_size_s)
                raw_text = extract_text(res_p)

            if sv_model is not None:
                res_sv = sv_model.generate(
                    input=audio_path,
                    language="auto",
                    use_itn=True,
                    batch_size_s=args.batch_size_s,
                )
                sv_raw = extract_text(res_sv)
                sv_clean, emotion, events = parse_sensevoice_output(sv_raw)
                if not raw_text:
                    raw_text = sv_clean

            final_text = format_with_tags(raw_text, emotion, events) if sv_model is not None else raw_text
            out = {
                "ok": True,
                "text": final_text,
                "raw_text": raw_text,
                "emotion": emotion,
                "events": events,
                "provider": "funasr",
                "mode": args.mode,
                "device": dev,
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
