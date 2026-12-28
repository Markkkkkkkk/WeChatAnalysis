package config

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

type Config struct {
	DataDir  string         `yaml:"data_dir"`
	SelfIDs  []string       `yaml:"self_ids"`
	Adapters AdaptersConfig `yaml:"adapters"`
	Enrich   EnrichConfig   `yaml:"enrich"`
	Render   RenderConfig   `yaml:"render"`
	Serve    ServeConfig    `yaml:"serve"`
	ExportAI ExportAIConfig `yaml:"export_ai"`
}

type ServeConfig struct {
	Addr string `yaml:"addr"`
}

type AdaptersConfig struct {
	Chatlog ChatlogAdapterConfig `yaml:"chatlog"`
}

type ChatlogAdapterConfig struct {
	BaseURL    string `yaml:"base_url"`
	TimeoutSec int    `yaml:"timeout_sec"`
}

type EnrichConfig struct {
	ASR         ASRConfig    `yaml:"asr"`
	OCR         OCRConfig    `yaml:"ocr"`
	Vision      VisionConfig `yaml:"vision"`
	Doc         DocConfig    `yaml:"doc"`
	Video       VideoConfig  `yaml:"video"`
	Concurrency int          `yaml:"concurrency"`
	RetryLimit  int          `yaml:"retry_limit"`
}

type ASRConfig struct {
	Provider        string `yaml:"provider"`
	Mode            string `yaml:"mode"`          // paraformer | sensevoice | hybrid
	PythonBin       string `yaml:"python_bin"`
	WorkerScript    string `yaml:"worker_script"`
	Model           string `yaml:"model"`
	EmotionModel    string `yaml:"emotion_model"` // e.g. iic/SenseVoiceSmall
	Device          string `yaml:"device"`
	MaxVRAMGB       int    `yaml:"max_vram_gb"`
	SherpaBin       string `yaml:"sherpa_bin"`
	SherpaModelDir  string `yaml:"sherpa_model_dir"`
	SherpaTokens    string `yaml:"sherpa_tokens"`
	WhisperCppBin   string `yaml:"whispercpp_bin"`
	WhisperCppModel string `yaml:"whispercpp_model"`
	APIBaseURL      string `yaml:"api_base_url"`
	APIKeyEnv       string `yaml:"api_key_env"`
	APIModel        string `yaml:"api_model"`
}

type OCRConfig struct {
	Provider      string `yaml:"provider"`
	MinImageBytes int64  `yaml:"min_image_bytes"`
	PythonBin     string `yaml:"python_bin"`
	WorkerScript  string `yaml:"worker_script"`
	Workers       int    `yaml:"workers"`
}

type VisionConfig struct {
	Provider     string `yaml:"provider"` // vlm | none
	PythonBin    string `yaml:"python_bin"`
	WorkerScript string `yaml:"worker_script"`
	Model        string `yaml:"model"`
	Device       string `yaml:"device"`
}

type DocConfig struct {
	Enabled         bool `yaml:"enabled"`
	MaxExtractChars int  `yaml:"max_extract_chars"`
}

type VideoConfig struct {
	FFmpegBin string `yaml:"ffmpeg_bin"`
}

type RenderConfig struct {
	Title                    string `yaml:"title"`
	ShowTranscriptsByDefault bool   `yaml:"show_transcripts_by_default"`
}

type ExportAIConfig struct {
	MaxInlineDocChars int  `yaml:"max_inline_doc_chars"`
	IncludeMediaPaths bool `yaml:"include_media_paths"`
}

func DefaultConfig() *Config {
	return &Config{
		DataDir: "./data",
		SelfIDs: []string{"wxid_me"},
		Adapters: AdaptersConfig{
			Chatlog: ChatlogAdapterConfig{
				BaseURL:    "http://127.0.0.1:5030",
				TimeoutSec: 30,
			},
		},
		Enrich: EnrichConfig{
			ASR: ASRConfig{
				Provider:     "funasr",
				Mode:         "hybrid",
				PythonBin:    "python",
				WorkerScript: "./plugins/asr_worker/funasr_worker.py",
				Model:        "paraformer-zh",
				EmotionModel: "iic/SenseVoiceSmall",
				Device:       "cuda",
				MaxVRAMGB:    4,
				APIBaseURL:   "https://api.openai.com/v1",
				APIKeyEnv:    "OPENAI_API_KEY",
				APIModel:     "whisper-1",
			},
			OCR: OCRConfig{
				Provider:      "mock",
				MinImageBytes: 8192,
				PythonBin:     "python",
				WorkerScript:  "./plugins/vision_worker/ocr_worker.py",
				Workers:       4,
			},
			Vision: VisionConfig{
				Provider:     "none",
				PythonBin:    "python",
				WorkerScript: "./plugins/vision_worker/vlm_worker.py",
				Model:        "Qwen/Qwen2-VL-2B-Instruct",
				Device:       "cuda",
			},
			Doc: DocConfig{
				Enabled:         true,
				MaxExtractChars: 4000,
			},
			Video: VideoConfig{
				FFmpegBin: "ffmpeg",
			},
			Concurrency: 1,
			RetryLimit:  3,
		},
		Render: RenderConfig{
			Title:                    "WeChat Local Archive",
			ShowTranscriptsByDefault: true,
		},
		Serve: ServeConfig{
			Addr: "127.0.0.1:8080",
		},
		ExportAI: ExportAIConfig{
			MaxInlineDocChars: 1200,
			IncludeMediaPaths: true,
		},
	}
}

func Load(path string) (*Config, error) {
	cfg := DefaultConfig()
	if path == "" {
		path = "config.local.yaml"
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	if err := yaml.Unmarshal(raw, cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "./data"
	}
	if cfg.Enrich.Concurrency <= 0 {
		cfg.Enrich.Concurrency = 1
	}
	if cfg.Enrich.RetryLimit <= 0 {
		cfg.Enrich.RetryLimit = 3
	}
	if cfg.Enrich.Doc.MaxExtractChars <= 0 {
		cfg.Enrich.Doc.MaxExtractChars = 4000
	}
	if cfg.ExportAI.MaxInlineDocChars <= 0 {
		cfg.ExportAI.MaxInlineDocChars = 1200
	}
	if cfg.Render.Title == "" {
		cfg.Render.Title = "WeChat Local Archive"
	}
	if cfg.Serve.Addr == "" {
		cfg.Serve.Addr = "127.0.0.1:8080"
	}
	if cfg.Enrich.ASR.Mode == "" {
		cfg.Enrich.ASR.Mode = "hybrid"
	}
	if cfg.Enrich.ASR.EmotionModel == "" {
		cfg.Enrich.ASR.EmotionModel = "iic/SenseVoiceSmall"
	}
	if cfg.Enrich.OCR.Workers <= 0 {
		cfg.Enrich.OCR.Workers = 4
	}
	if cfg.Enrich.OCR.PythonBin == "" {
		cfg.Enrich.OCR.PythonBin = cfg.Enrich.ASR.PythonBin
	}
	if cfg.Enrich.OCR.WorkerScript == "" {
		cfg.Enrich.OCR.WorkerScript = "./plugins/vision_worker/ocr_worker.py"
	}
	if cfg.Enrich.Vision.PythonBin == "" {
		cfg.Enrich.Vision.PythonBin = cfg.Enrich.ASR.PythonBin
	}
	if cfg.Enrich.Vision.WorkerScript == "" {
		cfg.Enrich.Vision.WorkerScript = "./plugins/vision_worker/vlm_worker.py"
	}
	if cfg.Enrich.Vision.Model == "" {
		cfg.Enrich.Vision.Model = "Qwen/Qwen2-VL-2B-Instruct"
	}
	if cfg.Enrich.Vision.Device == "" {
		cfg.Enrich.Vision.Device = "cuda"
	}
	return cfg, nil
}

func Save(path string, cfg *Config) error {
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

func (c *Config) ImportsDir() string   { return filepath.Join(c.DataDir, "imports") }
func (c *Config) ArchiveDir() string   { return filepath.Join(c.DataDir, "archive") }
func (c *Config) DBPath() string       { return filepath.Join(c.DataDir, "archive", "chat.sqlite") }
func (c *Config) MediaDir() string     { return filepath.Join(c.DataDir, "archive", "media") }
func (c *Config) HumanViewDir() string { return filepath.Join(c.DataDir, "human_view") }
func (c *Config) AIReadyDir() string   { return filepath.Join(c.DataDir, "ai_ready") }

func (c *Config) IsSelf(senderID string) bool {
	for _, id := range c.SelfIDs {
		if id != "" && id == senderID {
			return true
		}
	}
	return false
}
