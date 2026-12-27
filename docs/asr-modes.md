# ASR（语音转写）与情感识别多模式配置指南

所有语音转写与情感标注结果均按音频文件的 `SHA-256` 缓存在 `data/archive/chat.sqlite` 的 `media_tasks` 表中：**同一条语音永不重复计算，中断后精确断点续传。**

---

## 模式 1：`funasr`（中文最高精度 + 情感识别，推荐 GTX 1650 4GB 及以上）

支持三种 `--mode`：
* **`hybrid`（推荐默认）**：`Paraformer-zh`（最高中文文字精度 + VAD + 标点）+ `iic/SenseVoiceSmall`（情绪识别：开心/难过/生气/平静/担忧/惊讶 + 音频事件：笑声/哭泣/掌声/咳嗽/背景音乐），合计约 **2.5GB 显存**，GTX 1650 4GB 轻松运行。
* **`paraformer`**：纯 `Paraformer-zh` + VAD + 标点（约 1.5GB 显存），速度更快。
* **`sensevoice`**：纯 `SenseVoiceSmall`（约 0.9GB 显存），极速转写 + 情感标注。

### 一次性隔离环境配置（绝不污染系统全局 Python）
```powershell
conda create -n wechat-asr python=3.11 -y
conda activate wechat-asr

# 安装 CUDA 版 PyTorch（按 nvidia-smi 驱动支持选择 cu124 或 cu121）
pip install torch torchaudio --index-url https://download.pytorch.org/whl/cu124

# 安装 FunASR 及依赖
pip install -r plugins/asr_worker/requirements.txt -i https://pypi.tuna.tsinghua.edu.cn/simple
```

在 `config.local.yaml` 中将 `enrich.asr.python_bin` 指向该环境的 `python.exe`（如 `D:/soft/miniconda3/envs/wechat-asr/python.exe`），运行：
```powershell
.\bin\wechat-analysis.exe enrich --asr funasr --mode hybrid
```

---

## 模式 2：`sherpa-onnx`（零 Python、单文件中文高精度，推荐给普通开源用户）

无需安装 Python、Conda 或 PyTorch！从 [k2-fsa/sherpa-onnx Releases](https://github.com/k2-fsa/sherpa-onnx/releases) 下载单文件 `sherpa-onnx-offline.exe`，并下载 ONNX 版 `Paraformer-zh` 或 `SenseVoiceSmall` 模型目录，在 `config.local.yaml` 中配置：

```yaml
enrich:
  asr:
    provider: "sherpa-onnx"
    sherpa_bin: "./tools/sherpa-onnx-offline.exe"
    sherpa_model_dir: "./models/sherpa-onnx-sense-voice-zh-en-ja-ko-yue"
```

---

## 模式 3：`faster-whisper`（中英混杂 / 多语种高精度）

针对 **4GB 显存**，默认采用 `compute_type=int8_float16` 与 `medium` / `large-v3-turbo`：
```yaml
enrich:
  asr:
    provider: "faster-whisper"
    worker_script: "./plugins/asr_worker/whisper_worker.py"
    model: "medium"
    device: "cuda"
```

---

## 模式 4：`whispercpp`（零 Python 多语种单文件）

从 [whisper.cpp Releases](https://github.com/ggml-org/whisper.cpp/releases) 下载 `whisper-cli.exe` 与 `ggml-large-v3-turbo-q5_0.bin`，配置 `whispercpp_bin` 与 `whispercpp_model` 即可。

---

## 模式 5：`openai-api`（零显卡云端 API）

兼容任意 OpenAI `/v1/audio/transcriptions` 协议接口（OpenAI / 硅基流动 SiliconFlow / Groq 等）：
```powershell
$env:OPENAI_API_KEY="sk-xxxx"
.\bin\wechat-analysis.exe enrich --asr openai-api
```
