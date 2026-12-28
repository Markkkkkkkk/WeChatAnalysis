#!/usr/bin/env python3
"""
Persistent JSONL local Chinese Vision-Language Model worker (Qwen2-VL-2B-Instruct 4-bit NF4).
Fits comfortably in GTX 1650 4GB VRAM (~1.5GB allocated, ~2.2GB peak with batch=4).
Supports context-aware image, sticker, and 2x2 video keyframe storyboard understanding.

Protocol:
  Single: {"path": "...", "orig_name": "...", "kind": "image|sticker|video_grid", "context": "...", "ocr_hint": "..."}
  Batch:  {"items": [{...}, ...]}
"""

import argparse
import json
import os
import sys
import traceback


def load_vlm(model_name: str, device: str):
    import torch
    from modelscope import snapshot_download
    from transformers import AutoProcessor, BitsAndBytesConfig, Qwen2VLForConditionalGeneration

    dev = "cuda:0" if (device in ("auto", "cuda") and torch.cuda.is_available()) else "cpu"
    print(f"[vlm_worker] locating {model_name} via ModelScope...", file=sys.stderr, flush=True)
    model_dir = snapshot_download(model_name)

    processor = AutoProcessor.from_pretrained(model_dir, min_pixels=128 * 28 * 28, max_pixels=256 * 28 * 28)
    processor.tokenizer.padding_side = "left"

    if dev.startswith("cuda"):
        bnb = BitsAndBytesConfig(
            load_in_4bit=True,
            bnb_4bit_compute_dtype=torch.float16,
            bnb_4bit_quant_type="nf4",
            bnb_4bit_use_double_quant=True,
        )
        model = Qwen2VLForConditionalGeneration.from_pretrained(
            model_dir,
            quantization_config=bnb,
            device_map={"": dev},
            torch_dtype=torch.float16,
            use_kernels=False,
        )
    else:
        model = Qwen2VLForConditionalGeneration.from_pretrained(
            model_dir,
            torch_dtype=torch.float32,
            use_kernels=False,
        )
    model.eval()
    vram_mb = torch.cuda.memory_allocated() / (1024 * 1024) if dev.startswith("cuda") else 0
    print(f"[vlm_worker] ready on {dev} (VRAM={vram_mb:.0f} MB).", file=sys.stderr, flush=True)
    return model, processor, dev


def build_prompt(kind: str, context: str, ocr_hint: str) -> str:
    ctx_parts = []
    if context:
        ctx_parts.append(f"聊天上下文(仅供参考，以画面为准)：{context}")
    if ocr_hint:
        ctx_parts.append(f"图中少量文字：{ocr_hint}")
    ctx_block = ("\n" + "\n".join(ctx_parts) + "\n") if ctx_parts else "\n"

    if kind == "video_grid":
        return (
            "这是同一段视频的4帧拼图（左上→右上→左下→右下）。"
            + ctx_block
            + "请用一句话（不超过30字）概括视频画面场景和核心内容，不要重复，格式：[视频画面:一句话描述]"
        )
    if kind == "sticker":
        return (
            "这是一个微信表情包。"
            + ctx_block
            + "请用极简短语（不超过15字）概括形象和情绪，不要重复，格式：[表情包:描述]"
        )
    return (
        "请看这张微信聊天图片。"
        + ctx_block
        + "请用一句话（不超过30字）概括类别和画面要点，不要重复，格式：[类别:人物/宠物/风景/美食/日常/物品/表情包/截图|内容:简短描述]"
    )


def open_image_rgb(path: str, kind: str):
    from PIL import Image

    max_side = 560 if kind == "video_grid" else 392
    with Image.open(path) as im:
        try:
            im.seek(0)
        except Exception:
            pass
        rgb = im.convert("RGB")
        rgb.thumbnail((max_side, max_side), Image.Resampling.BILINEAR)
        return rgb


def infer_batch(items: list, model, processor, dev: str, max_new_tokens: int):
    import torch

    if not items:
        return []

    images = []
    texts = []
    valid_indices = []
    results = [None] * len(items)

    for idx, it in enumerate(items):
        try:
            kind = it.get("kind") or "image"
            im = open_image_rgb(it["path"], kind)
            prompt = build_prompt(kind, (it.get("context") or "").strip(), (it.get("ocr_hint") or "").strip())
            msgs = [{"role": "user", "content": [{"type": "image", "image": im}, {"type": "text", "text": prompt}]}]
            chat_text = processor.apply_chat_template(msgs, tokenize=False, add_generation_prompt=True)
            images.append(im)
            texts.append(chat_text)
            valid_indices.append(idx)
        except Exception as exc:
            results[idx] = {"ok": False, "error": f"load image failed: {exc}"}

    if not valid_indices:
        return results

    try:
        inputs = processor(text=texts, images=images, padding=True, return_tensors="pt").to(dev)
        prompt_len = inputs.input_ids.shape[1]
        with torch.inference_mode():
            gen = model.generate(**inputs, max_new_tokens=max_new_tokens, do_sample=False, repetition_penalty=1.15)
        decoded = processor.batch_decode(gen[:, prompt_len:], skip_special_tokens=True)
        for j, idx in enumerate(valid_indices):
            clean = " ".join(decoded[j].strip().splitlines()).strip()
            results[idx] = {
                "ok": True,
                "text": clean,
                "provider": "vlm",
                "device": dev,
            }
        return results
    except Exception as batch_exc:
        print(f"[vlm_worker] batch fallback to single ({batch_exc})", file=sys.stderr, flush=True)
        if dev.startswith("cuda"):
            torch.cuda.empty_cache()
        for j, idx in enumerate(valid_indices):
            try:
                inputs = processor(text=[texts[j]], images=[images[j]], padding=True, return_tensors="pt").to(dev)
                with torch.inference_mode():
                    gen = model.generate(**inputs, max_new_tokens=max_new_tokens, do_sample=False, repetition_penalty=1.15)
                out_txt = processor.batch_decode(gen[:, inputs.input_ids.shape[1]:], skip_special_tokens=True)[0]
                clean = " ".join(out_txt.strip().splitlines()).strip()
                results[idx] = {"ok": True, "text": clean, "provider": "vlm", "device": dev}
            except Exception as exc:
                results[idx] = {"ok": False, "error": f"{exc}", "trace": traceback.format_exc(limit=2)}
        return results


def main():
    proto_out = sys.stdout
    sys.stdout = sys.stderr

    parser = argparse.ArgumentParser()
    parser.add_argument("--model", default="Qwen/Qwen2-VL-2B-Instruct")
    parser.add_argument("--device", default="cuda")
    parser.add_argument("--max-tokens", type=int, default=40)
    args = parser.parse_args()

    model, processor, dev = load_vlm(args.model, args.device)

    for raw_line in sys.stdin:
        line = raw_line.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
            if "items" in req and isinstance(req["items"], list):
                res_list = infer_batch(req["items"], model, processor, dev, args.max_tokens)
                out = {"ok": True, "results": res_list}
            else:
                res_list = infer_batch([req], model, processor, dev, args.max_tokens)
                out = res_list[0]
        except Exception as exc:
            out = {"ok": False, "error": f"{exc}", "trace": traceback.format_exc(limit=2)}
        proto_out.write(json.dumps(out, ensure_ascii=False) + "\n")
        proto_out.flush()


if __name__ == "__main__":
    main()
