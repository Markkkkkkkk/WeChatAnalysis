# WeChatAnalysis (`wechat-analysis`)

[![CI](https://github.com/Markkkkkkkk/WeChatAnalysis/actions/workflows/ci.yml/badge.svg)](https://github.com/Markkkkkkkk/WeChatAnalysis/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-green.svg)](LICENSE)

一个**纯 Go 单文件、零运行时依赖、代码与隐私数据严格隔离**的微信 4.x 聊天记录归档、跨月全文检索与 AI 深度分析预处理工具。

专为 **20GB+ 大体量聊天记录**、**多设备记录无损合并（公司电脑 + 手机 + 家用电脑）**、**断点续传** 和 **双视图输出** 设计：
- **人类离线查看版 (`data/human_view/`)**：按月分片静态 HTML，仿微信气泡界面，支持搜索、按类型筛选、原位播放语音/视频、点击放大原图与下载附件；直接引用底层单份媒体（零冗余拷贝），20G 也能秒开。
- **跨月毫秒级全文检索 (`wechat-analysis serve`)**：内嵌本地轻量 HTTP 服务 + **SQLite FTS5 (`trigram`) 中文全文索引**，跨年份秒搜文字、语音转写、情感标签、图片 OCR 与文档内容。
- **AI 分析就绪版 (`data/ai_ready/`)**：把带情感/事件标注的语音转写（FunASR `Paraformer-zh` + `SenseVoiceSmall`）、图片 OCR、文档正文按时间线融合为紧凑的按月 Markdown、`enriched.jsonl` 和 `stats.json`，可选 `--anonymize` 隐私脱敏开关。

---

## 架构总览

```text
多端数据源 (WeFlow ChatLab JSON/JSONL | sjzar/chatlog API/JSON)
        │
        ▼  [import / pull] ── server_id 幂等去重合并 + 水位线增量拉取
┌────────────────────────────────────────────────────────────────┐
│  单一事实来源 (data/archive/) — 20G 媒体 SHA-256 单份原子存储  │
│  ├── chat.sqlite (WAL模式 / FTS5 trigram索引 / 任务断点状态表) │
│  └── media/ (images / voices / videos / files 全局只存一份)    │
└──────────────┬──────────────────────────┬──────────────────────┘
               │ [enrich] 断点续传预处理   │
               │ (ASR+情感 / OCR / 文档)   │
               ▼                          ▼
   data/human_view/ + [serve]      data/ai_ready/ (AI分析包)
   ├── 离线双击按月看 (0冗余)      └── <conv>/
   └── http://127.0.0.1:8080           ├── README_INDEX.md
       (SQLite FTS5 全局检索)          ├── months/YYYY-MM.md
                                       ├── enriched.jsonl
                                       └── stats.json
```

---

## 快速开始（小样本 1 分钟跑通）

普通用户可直接从 Releases 下载对应系统（Windows `.exe` / macOS Apple Silicon & Intel / Linux）的单文件压缩包，**无需安装 Go 或任何运行环境**；开发者也可从源码一键编译：

```powershell
# 1. 编译纯 Go 单文件（CGO_ENABLED=0，仅 ~13MB）
go build -trimpath -ldflags="-s -w" -o bin/wechat-analysis.exe ./cmd/wechat-analysis

# 2. 初始化本地目录与配置（data/ 与 config.local.yaml 已被 .gitignore 严格屏蔽）
.\bin\wechat-analysis.exe init

# 3. 生成双设备模拟小样本（含重叠消息、各自独有消息、WAV语音、PNG图片、TXT/CSV文件）
.\bin\wechat-analysis.exe demo-gen

# 4. 导入手机端与公司电脑端数据，验证无损去重合并
.\bin\wechat-analysis.exe import --input data/imports/demo_phone --source phone
.\bin\wechat-analysis.exe import --input data/imports/demo_company_pc --source company_pc

# 5. 运行媒体预处理（支持 --limit 模拟中断，再次运行无缝断点续传）
.\bin\wechat-analysis.exe enrich --asr mock --ocr mock --limit 2
.\bin\wechat-analysis.exe enrich --asr mock --ocr mock

# 6. 生成人类离线查看版 & AI 分析包（可选 --anonymize 脱敏）
.\bin\wechat-analysis.exe render
.\bin\wechat-analysis.exe export-ai

# 7. 启动本地 SQLite FTS5 跨月全文检索服务（可选）
.\bin\wechat-analysis.exe serve --addr 127.0.0.1:8080
```

---

## 语音转写（ASR）与情感识别多模式对比

核心归档与检索永远是 **~12MB 纯 Go 单文件**；语音转写采用**可插拔 Provider 架构**，用户可按硬件与精度自由切换（详见 [`docs/asr-modes.md`](docs/asr-modes.md)）：

| 模式 (`--asr`) | 中文精度 | 情绪/事件识别 | 依赖轻量度 | 显存需求 (适配 GTX 1650 4GB) | 适用人群 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **`funasr` (`--mode hybrid`)** | **★★★★★ 最高** | **支持**（开心/生气/难过/笑声/哭泣等） | 需独立 Conda Python Worker | ~2.5GB VRAM (`Paraformer-zh` + `SenseVoiceSmall`) | **追求最高中文精度 + 对话情感分析（推荐自用）** |
| **`funasr` (`--mode paraformer`)** | **★★★★★ 最高** | 无 | 需独立 Conda Python Worker | ~1.5GB VRAM | 纯文字转写最高中文精度 |
| **`sherpa-onnx`** | **★★★★☆ 极高** | 支持 (SenseVoice ONNX) | **零 Python**（单文件二进制） | CPU / CUDA 均可 | **开源普通用户免配环境首选** |
| **`faster-whisper`** | ★★★★☆ 高 | 无 | 需 Python Worker | ~2–3GB VRAM (`int8_float16`) | 中英混杂 / 多语种对话 |
| **`whispercpp`** | ★★★★☆ 高 | 无 | **零 Python**（单文件二进制） | ~2.5GB VRAM (`q5_0`) 或 CPU | 零 Python 多语种 |
| **`openai-api`** | ★★★★☆～★★★★★ | 取决于接口 | **零 Python、零显卡** | 无 | 无独显用户（兼容 OpenAI/硅基流动/Groq） |
| **`mock`** | 测试用 | 无 | 无 | 无 | 单元测试与流程冒烟验证 |

---

## 微信 4.2.x（如 4.2.1.57）真实数据接入

1. **多端合并**：手机微信通过 `我 → 设置 → 通用 → 聊天记录迁移与备份 → 迁移 → 迁移到电脑` 将目标对话合并至本机微信（若有多台电脑，也可分别导出后直接用本工具 `import` 按 `server_id` 无损合并）。
2. **导出结构化数据**：
   - **WeFlow（推荐支持 4.2.x）**：导出为 `chatlab-jsonl`（流式低内存，适合 20G 大对话），运行 `.\bin\wechat-analysis.exe import --input "<导出目录>" --source home_pc`。
   - **sjzar/chatlog**：启动 `chatlog server` 后运行 `.\bin\wechat-analysis.exe pull --url http://127.0.0.1:5030 --talker "<wxid>"`。
3. **AI 深度自我复盘与关系分析**：参考 [`docs/ai-analysis-prompts.md`](docs/ai-analysis-prompts.md) 的结构化提示词模板。

---

## 断点续传与隐私保障

* **SQLite WAL + 幂等 Upsert**：按 `(conversation_id, server_id)` 自动合并去重，中断不坏库。
* **媒体原子写入 + SHA-256 去重**：流式哈希计算，先写 `.tmp` 再原子重命名，20G 媒体全局单份存放。
* **任务级状态机 (`media_tasks`)**：每完成 1 条立刻落盘，启动自动恢复异常崩溃卡在 `running` 的任务，支持 `Ctrl+C` 优雅退出。
* **可选脱敏导出 (`--anonymize`)**：默认关闭；开启后自动将姓名、手机号、微信号、邮箱、身份证/银行卡号替换为占位符，映射表仅保存在本地 `_anonymize_map.local.json`。

---

## 双平台自动发版（GitHub Releases + Gitee 发行版）

本仓库已内置 [`.github/workflows/release.yml`](.github/workflows/release.yml) 跨平台编译流水线：
1. 在 GitHub 仓库 `Settings → Secrets and variables → Actions` 新增一个 Secret：`GITEE_TOKEN`（你的 Gitee 私人令牌，勾选 `projects` 权限）；
2. 每次发版只需在本地打标签并推送到 Gitee：
   ```powershell
   git tag v0.1.0
   git push origin v0.1.0
   ```
3. Gitee 自动镜像 Tag 到 GitHub → GitHub Actions 免费编译 **Windows / macOS (M芯片 & Intel) / Linux** 四平台单文件压缩包 → **自动同时发布到 GitHub Releases 与 Gitee 发行版**，海内外用户均可满速直下。

---

## License

[MIT](LICENSE)
