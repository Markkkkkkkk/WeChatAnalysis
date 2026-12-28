package enrich

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Markkkkkkkk/WeChatAnalysis/internal/config"
)

type Result struct {
	Text string
	JSON string
}

type Provider interface {
	Name() string
	Process(ctx context.Context, filePath string, origName string) (*Result, error)
	Close() error
}

type BatchItem struct {
	FilePath string
	OrigName string
	Kind     string
	Context  string
	OCRHint  string
}

type BatchItemResult struct {
	Result *Result
	Err    error
}

// ContextProvider is an optional interface for providers that accept conversation context and hints.
type ContextProvider interface {
	Provider
	ProcessWithContext(ctx context.Context, item BatchItem) (*Result, error)
}

// BatchProvider is an optional interface for GPU/CPU-pool workers that process multiple items per call.
type BatchProvider interface {
	Provider
	BatchSize() int
	ProcessBatch(ctx context.Context, items []BatchItem) ([]BatchItemResult, error)
}

// --- Mock Providers (deterministic offline testing) ---

type MockASRProvider struct{}

func (m *MockASRProvider) Name() string { return "mock" }
func (m *MockASRProvider) Close() error { return nil }
func (m *MockASRProvider) Process(ctx context.Context, filePath, origName string) (*Result, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return nil, err
	}
	base := origName
	if base == "" {
		base = filepath.Base(filePath)
	}
	text := fmt.Sprintf("[模拟转写:%s] 已确认明天的方案细节，文件已发群里。", strings.TrimSuffix(base, filepath.Ext(base)))
	meta, _ := json.Marshal(map[string]any{
		"provider":   "mock",
		"size_bytes": info.Size(),
		"file":       base,
	})
	return &Result{Text: text, JSON: string(meta)}, nil
}

type MockOCRProvider struct{}

func (m *MockOCRProvider) Name() string { return "mock" }
func (m *MockOCRProvider) Close() error { return nil }
func (m *MockOCRProvider) Process(ctx context.Context, filePath, origName string) (*Result, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cfg, format, err := image.DecodeConfig(f)
	dim := "unknown"
	if err == nil {
		dim = fmt.Sprintf("%dx%d %s", cfg.Width, cfg.Height, format)
	}
	base := origName
	if base == "" {
		base = filepath.Base(filePath)
	}
	text := fmt.Sprintf("[模拟OCR:%s] 图片尺寸 %s，包含关键日程与项目说明文字。", base, dim)
	meta, _ := json.Marshal(map[string]any{
		"provider": "mock",
		"dim":      dim,
		"file":     base,
	})
	return &Result{Text: text, JSON: string(meta)}, nil
}

// --- Built-in Pure-Go Document Extractor ---

type BuiltinDocProvider struct {
	MaxChars int
}

func (d *BuiltinDocProvider) Name() string { return "builtin-doc" }
func (d *BuiltinDocProvider) Close() error { return nil }
func (d *BuiltinDocProvider) Process(ctx context.Context, filePath, origName string) (*Result, error) {
	ext := strings.ToLower(filepath.Ext(filePath))
	switch ext {
	case ".txt", ".md", ".csv", ".json", ".jsonl", ".log", ".yaml", ".yml", ".xml", ".ini":
		raw, err := os.ReadFile(filePath)
		if err != nil {
			return nil, err
		}
		text := strings.TrimSpace(string(raw))
		if !utf8.ValidString(text) {
			text = strings.ToValidUTF8(text, "")
		}
		maxChars := d.MaxChars
		if maxChars <= 0 {
			maxChars = 4000
		}
		runes := []rune(text)
		truncated := false
		if len(runes) > maxChars {
			text = string(runes[:maxChars]) + "...(truncated)"
			truncated = true
		}
		meta, _ := json.Marshal(map[string]any{
			"ext":       ext,
			"orig_name": origName,
			"truncated": truncated,
		})
		return &Result{Text: text, JSON: string(meta)}, nil
	default:
		info, err := os.Stat(filePath)
		if err != nil {
			return nil, err
		}
		text := fmt.Sprintf("[二进制文档 %s, %d bytes, 需配合可选插件解析正文]", origName, info.Size())
		meta, _ := json.Marshal(map[string]any{"ext": ext, "size_bytes": info.Size()})
		return &Result{Text: text, JSON: string(meta)}, nil
	}
}

// --- Persistent JSONL Python Worker Provider (FunASR / Faster-Whisper) ---

type JSONLWorkerProvider struct {
	providerName string
	pythonBin    string
	scriptPath   string
	extraArgs    []string

	mu     sync.Mutex
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Scanner
}

func NewJSONLWorkerProvider(name, pythonBin, scriptPath string, extraArgs []string) *JSONLWorkerProvider {
	return &JSONLWorkerProvider{
		providerName: name,
		pythonBin:    pythonBin,
		scriptPath:   scriptPath,
		extraArgs:    extraArgs,
	}
}

func (p *JSONLWorkerProvider) Name() string { return p.providerName }

func (p *JSONLWorkerProvider) BatchSize() int {
	switch p.providerName {
	case "funasr":
		return 8
	case "rapidocr":
		return 16
	case "vlm":
		return 4
	default:
		return 1
	}
}

func (p *JSONLWorkerProvider) ProcessWithContext(ctx context.Context, item BatchItem) (*Result, error) {
	res, err := p.ProcessBatch(ctx, []BatchItem{item})
	if err != nil {
		return nil, err
	}
	if len(res) == 0 {
		return nil, fmt.Errorf("empty worker response")
	}
	return res[0].Result, res[0].Err
}

func (p *JSONLWorkerProvider) ProcessBatch(ctx context.Context, items []BatchItem) ([]BatchItemResult, error) {
	if len(items) == 0 {
		return nil, nil
	}
	if len(items) == 1 && items[0].Kind == "" && items[0].Context == "" && items[0].OCRHint == "" {
		res, err := p.Process(ctx, items[0].FilePath, items[0].OrigName)
		return []BatchItemResult{{Result: res, Err: err}}, nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if err := p.ensureStarted(); err != nil {
		return nil, err
	}
	payloadItems := make([]map[string]string, len(items))
	for i, it := range items {
		absPath, err := filepath.Abs(it.FilePath)
		if err != nil {
			absPath = it.FilePath
		}
		m := map[string]string{
			"path":      absPath,
			"orig_name": it.OrigName,
		}
		if it.Kind != "" {
			m["kind"] = it.Kind
		}
		if it.Context != "" {
			m["context"] = it.Context
		}
		if it.OCRHint != "" {
			m["ocr_hint"] = it.OCRHint
		}
		payloadItems[i] = m
	}
	reqBytes, _ := json.Marshal(map[string]any{"items": payloadItems})
	if _, err := p.stdin.Write(append(reqBytes, '\n')); err != nil {
		_ = p.closeLocked()
		return nil, fmt.Errorf("write worker batch request: %w", err)
	}
	if !p.stdout.Scan() {
		scanErr := p.stdout.Err()
		_ = p.closeLocked()
		if scanErr != nil {
			return nil, fmt.Errorf("read worker batch response: %w", scanErr)
		}
		return nil, fmt.Errorf("worker %s exited unexpectedly", p.providerName)
	}
	var resp struct {
		OK      bool              `json:"ok"`
		Error   string            `json:"error"`
		Results []json.RawMessage `json:"results"`
	}
	if err := json.Unmarshal(p.stdout.Bytes(), &resp); err != nil {
		return nil, fmt.Errorf("invalid worker batch json: %w", err)
	}
	if !resp.OK {
		return nil, fmt.Errorf("worker %s batch error: %s", p.providerName, resp.Error)
	}
	if len(resp.Results) != len(items) {
		return nil, fmt.Errorf("worker %s batch length mismatch: expected %d, got %d", p.providerName, len(items), len(resp.Results))
	}

	out := make([]BatchItemResult, len(items))
	for i, raw := range resp.Results {
		var itemResp struct {
			OK    bool   `json:"ok"`
			Text  string `json:"text"`
			Error string `json:"error"`
		}
		if err := json.Unmarshal(raw, &itemResp); err != nil {
			out[i] = BatchItemResult{Err: fmt.Errorf("invalid item json: %w", err)}
			continue
		}
		if !itemResp.OK {
			out[i] = BatchItemResult{Err: fmt.Errorf("worker %s error: %s", p.providerName, itemResp.Error)}
			continue
		}
		out[i] = BatchItemResult{
			Result: &Result{Text: strings.TrimSpace(itemResp.Text), JSON: string(raw)},
		}
	}
	return out, nil
}

func (p *JSONLWorkerProvider) ensureStarted() error {
	if p.cmd != nil {
		return nil
	}
	args := append([]string{"-u", p.scriptPath}, p.extraArgs...)
	cmd := exec.Command(p.pythonBin, args...)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("worker stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("worker stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s worker (%s %s): %w", p.providerName, p.pythonBin, p.scriptPath, err)
	}
	p.cmd = cmd
	p.stdin = stdin
	p.stdout = bufio.NewScanner(stdout)
	p.stdout.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	return nil
}

func (p *JSONLWorkerProvider) Process(ctx context.Context, filePath, origName string) (*Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if err := p.ensureStarted(); err != nil {
		return nil, err
	}
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		absPath = filePath
	}
	reqBytes, _ := json.Marshal(map[string]string{
		"path":      absPath,
		"orig_name": origName,
	})
	if _, err := p.stdin.Write(append(reqBytes, '\n')); err != nil {
		_ = p.closeLocked()
		return nil, fmt.Errorf("write worker request: %w", err)
	}
	if !p.stdout.Scan() {
		scanErr := p.stdout.Err()
		_ = p.closeLocked()
		if scanErr != nil {
			return nil, fmt.Errorf("read worker response: %w", scanErr)
		}
		return nil, fmt.Errorf("worker %s exited unexpectedly", p.providerName)
	}
	line := p.stdout.Bytes()
	var resp struct {
		OK    bool   `json:"ok"`
		Text  string `json:"text"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, fmt.Errorf("invalid worker json: %w", err)
	}
	if !resp.OK {
		return nil, fmt.Errorf("worker %s error: %s", p.providerName, resp.Error)
	}
	return &Result{Text: strings.TrimSpace(resp.Text), JSON: string(line)}, nil
}

func (p *JSONLWorkerProvider) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closeLocked()
}

func (p *JSONLWorkerProvider) closeLocked() error {
	if p.stdin != nil {
		_ = p.stdin.Close()
		p.stdin = nil
	}
	if p.cmd != nil {
		_ = p.cmd.Wait()
		p.cmd = nil
	}
	return nil
}

// --- Zero-Python sherpa-onnx Provider (Chinese Paraformer / SenseVoice ONNX) ---

type SherpaOnnxProvider struct {
	BinPath    string
	ModelDir   string
	TokensPath string
}

func (s *SherpaOnnxProvider) Name() string { return "sherpa-onnx" }
func (s *SherpaOnnxProvider) Close() error { return nil }
func (s *SherpaOnnxProvider) Process(ctx context.Context, filePath, origName string) (*Result, error) {
	if s.BinPath == "" || s.ModelDir == "" {
		return nil, fmt.Errorf("sherpa-onnx requires sherpa_bin and sherpa_model_dir in config")
	}
	tokens := s.TokensPath
	if tokens == "" {
		tokens = filepath.Join(s.ModelDir, "tokens.txt")
	}
	modelFile := filepath.Join(s.ModelDir, "model.int8.onnx")
	if _, err := os.Stat(modelFile); err != nil {
		modelFile = filepath.Join(s.ModelDir, "model.onnx")
	}

	args := []string{"--tokens=" + tokens}
	lowerDir := strings.ToLower(s.ModelDir)
	if strings.Contains(lowerDir, "sense") {
		args = append(args, "--sense-voice-model="+modelFile, "--sense-voice-use-itn=true")
	} else {
		args = append(args, "--paraformer="+modelFile)
	}
	args = append(args, filePath)

	cmd := exec.CommandContext(ctx, s.BinPath, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("sherpa-onnx failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	text := extractSherpaText(string(out))
	meta, _ := json.Marshal(map[string]any{
		"provider": "sherpa-onnx",
		"model":    filepath.Base(s.ModelDir),
	})
	return &Result{Text: text, JSON: string(meta)}, nil
}

func extractSherpaText(raw string) string {
	// sherpa-onnx-offline prints a JSON object line containing {"text": "..."}
	lines := strings.Split(raw, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "{") && strings.Contains(line, `"text"`) {
			var obj struct {
				Text string `json:"text"`
			}
			if json.Unmarshal([]byte(line), &obj) == nil && strings.TrimSpace(obj.Text) != "" {
				return strings.TrimSpace(obj.Text)
			}
		}
	}
	return strings.TrimSpace(raw)
}

// --- Zero-Python whisper.cpp Provider ---

type WhisperCppProvider struct {
	BinPath   string
	ModelPath string
}

func (w *WhisperCppProvider) Name() string { return "whispercpp" }
func (w *WhisperCppProvider) Close() error { return nil }
func (w *WhisperCppProvider) Process(ctx context.Context, filePath, origName string) (*Result, error) {
	if w.BinPath == "" || w.ModelPath == "" {
		return nil, fmt.Errorf("whispercpp requires whispercpp_bin and whispercpp_model in config")
	}
	cmd := exec.CommandContext(ctx, w.BinPath, "-m", w.ModelPath, "-f", filePath, "-l", "zh", "--no-timestamps")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("whispercpp failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	text := strings.TrimSpace(string(out))
	meta, _ := json.Marshal(map[string]any{"provider": "whispercpp", "model": filepath.Base(w.ModelPath)})
	return &Result{Text: text, JSON: string(meta)}, nil
}

// --- OpenAI-Compatible Cloud API ASR Provider ---

type OpenAIASRProvider struct {
	BaseURL string
	APIKey  string
	Model   string
}

func (o *OpenAIASRProvider) Name() string { return "openai-api" }
func (o *OpenAIASRProvider) Close() error { return nil }
func (o *OpenAIASRProvider) Process(ctx context.Context, filePath, origName string) (*Result, error) {
	if o.APIKey == "" {
		return nil, fmt.Errorf("openai-api ASR requires API key env var to be set")
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filepath.Base(filePath))
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(part, f); err != nil {
		return nil, err
	}
	_ = mw.WriteField("model", o.Model)
	_ = mw.WriteField("language", "zh")
	_ = mw.Close()

	endpoint := strings.TrimRight(o.BaseURL, "/") + "/audio/transcriptions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+o.APIKey)
	req.Header.Set("Content-Type", mw.FormDataContentType())

	client := &http.Client{Timeout: 120 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("asr api HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	var parsed struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, err
	}
	return &Result{Text: strings.TrimSpace(parsed.Text), JSON: string(respBytes)}, nil
}

// --- Video Audio Extractor Wrapper ---

type VideoASRProvider struct {
	FFmpegBin string
	ASR       Provider
}

func (v *VideoASRProvider) Name() string { return "video+" + v.ASR.Name() }
func (v *VideoASRProvider) Close() error { return nil }
func (v *VideoASRProvider) Process(ctx context.Context, filePath, origName string) (*Result, error) {
	if v.ASR.Name() == "mock" {
		return v.ASR.Process(ctx, filePath, origName)
	}
	ffmpeg := v.FFmpegBin
	if ffmpeg == "" {
		ffmpeg = "ffmpeg"
	}
	tmpWav := filepath.Join(os.TempDir(), fmt.Sprintf("wechat_archive_vid_%d.wav", time.Now().UnixNano()))
	defer os.Remove(tmpWav)

	cmd := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-loglevel", "error", "-y", "-i", filePath, "-vn", "-ac", "1", "-ar", "16000", tmpWav)
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		lower := strings.ToLower(msg)
		if strings.Contains(lower, "does not contain any stream") || strings.Contains(lower, "matches no streams") {
			return &Result{Text: "(无音轨视频)", JSON: `{"no_audio":true,"provider":"ffmpeg"}`}, nil
		}
		return nil, fmt.Errorf("ffmpeg extract audio failed: %w (%s)", err, msg)
	}
	if info, err := os.Stat(tmpWav); err != nil || info.Size() <= 44 {
		return &Result{Text: "(无音轨视频)", JSON: `{"no_audio":true,"provider":"ffmpeg"}`}, nil
	}
	return v.ASR.Process(ctx, tmpWav, origName)
}

// --- Video Keyframe Storyboard + Vision Wrapper ---

type VideoVisionProvider struct {
	FFmpegBin string
	Vision    Provider
}

func (v *VideoVisionProvider) Name() string { return "video+" + v.Vision.Name() }
func (v *VideoVisionProvider) Close() error { return nil }
func (v *VideoVisionProvider) Process(ctx context.Context, filePath, origName string) (*Result, error) {
	return v.ProcessWithContext(ctx, BatchItem{FilePath: filePath, OrigName: origName, Kind: "video_grid"})
}

func (v *VideoVisionProvider) ProcessWithContext(ctx context.Context, item BatchItem) (*Result, error) {
	ffmpeg := v.FFmpegBin
	if ffmpeg == "" {
		ffmpeg = "ffmpeg"
	}
	tmpGrid := filepath.Join(os.TempDir(), fmt.Sprintf("wechat_archive_grid_%d.jpg", time.Now().UnixNano()))
	defer os.Remove(tmpGrid)

	// Extract up to 4 evenly-spaced frames into a 2x2 storyboard grid; fallback to first frame if very short.
	vf := "select='not(mod(n,15))',scale=336:336:force_original_aspect_ratio=decrease,pad=336:336:(ow-iw)/2:(oh-ih)/2,tile=2x2"
	cmd := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-loglevel", "error", "-y", "-i", item.FilePath, "-vf", vf, "-frames:v", "1", "-q:v", "3", tmpGrid)
	_ = cmd.Run()

	if info, err := os.Stat(tmpGrid); err != nil || info.Size() == 0 {
		// Fallback for ultra-short videos (< 45 frames): extract 1st frame directly
		cmd2 := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-loglevel", "error", "-y", "-i", item.FilePath, "-frames:v", "1", "-q:v", "3", tmpGrid)
		if out, err2 := cmd2.CombinedOutput(); err2 != nil {
			return nil, fmt.Errorf("ffmpeg extract video keyframes failed: %w (%s)", err2, strings.TrimSpace(string(out)))
		}
	}

	gridItem := BatchItem{
		FilePath: tmpGrid,
		OrigName: item.OrigName,
		Kind:     "video_grid",
		Context:  item.Context,
		OCRHint:  item.OCRHint,
	}
	if cp, ok := v.Vision.(ContextProvider); ok {
		return cp.ProcessWithContext(ctx, gridItem)
	}
	return v.Vision.Process(ctx, tmpGrid, item.OrigName)
}

// BuildProviders creates the configured provider map for asr, ocr, vision, doc, video_asr, and video_vision.
func BuildProviders(cfg *config.Config, asrOverride, ocrOverride string) (map[string]Provider, error) {
	return BuildProvidersWithVision(cfg, asrOverride, ocrOverride, "")
}

func BuildProvidersWithVision(cfg *config.Config, asrOverride, ocrOverride, visionOverride string) (map[string]Provider, error) {
	asrMode := cfg.Enrich.ASR.Provider
	if asrOverride != "" {
		asrMode = asrOverride
	}
	ocrMode := cfg.Enrich.OCR.Provider
	if ocrOverride != "" {
		ocrMode = ocrOverride
	}

	var asrProv Provider
	switch strings.ToLower(asrMode) {
	case "mock":
		asrProv = &MockASRProvider{}
	case "funasr":
		script := cfg.Enrich.ASR.WorkerScript
		if script == "" {
			script = "./plugins/asr_worker/funasr_worker.py"
		}
		mode := cfg.Enrich.ASR.Mode
		if mode == "" {
			mode = "hybrid"
		}
		emotionModel := cfg.Enrich.ASR.EmotionModel
		if emotionModel == "" {
			emotionModel = "iic/SenseVoiceSmall"
		}
		asrProv = NewJSONLWorkerProvider("funasr", cfg.Enrich.ASR.PythonBin, script, []string{
			"--model", cfg.Enrich.ASR.Model,
			"--mode", mode,
			"--emotion-model", emotionModel,
			"--device", cfg.Enrich.ASR.Device,
		})
	case "sherpa-onnx":
		asrProv = &SherpaOnnxProvider{
			BinPath:    cfg.Enrich.ASR.SherpaBin,
			ModelDir:   cfg.Enrich.ASR.SherpaModelDir,
			TokensPath: cfg.Enrich.ASR.SherpaTokens,
		}
	case "faster-whisper":
		script := cfg.Enrich.ASR.WorkerScript
		if script == "" || strings.Contains(script, "funasr") {
			script = "./plugins/asr_worker/whisper_worker.py"
		}
		asrProv = NewJSONLWorkerProvider("faster-whisper", cfg.Enrich.ASR.PythonBin, script, []string{
			"--model", cfg.Enrich.ASR.Model,
			"--device", cfg.Enrich.ASR.Device,
		})
	case "whispercpp":
		asrProv = &WhisperCppProvider{
			BinPath:   cfg.Enrich.ASR.WhisperCppBin,
			ModelPath: cfg.Enrich.ASR.WhisperCppModel,
		}
	case "openai-api":
		asrProv = &OpenAIASRProvider{
			BaseURL: cfg.Enrich.ASR.APIBaseURL,
			APIKey:  os.Getenv(cfg.Enrich.ASR.APIKeyEnv),
			Model:   cfg.Enrich.ASR.APIModel,
		}
	case "none", "":
		asrProv = nil
	default:
		return nil, fmt.Errorf("unknown asr provider %q", asrMode)
	}

	var ocrProv Provider
	switch strings.ToLower(ocrMode) {
	case "mock":
		ocrProv = &MockOCRProvider{}
	case "rapidocr":
		script := cfg.Enrich.OCR.WorkerScript
		if script == "" {
			script = "./plugins/vision_worker/ocr_worker.py"
		}
		pyBin := cfg.Enrich.OCR.PythonBin
		if pyBin == "" {
			pyBin = cfg.Enrich.ASR.PythonBin
		}
		workers := cfg.Enrich.OCR.Workers
		if workers <= 0 {
			workers = 4
		}
		ocrProv = NewJSONLWorkerProvider("rapidocr", pyBin, script, []string{
			"--workers", fmt.Sprintf("%d", workers),
		})
	case "none", "":
		ocrProv = nil
	default:
		return nil, fmt.Errorf("unknown ocr provider %q (supported: rapidocr, mock, none)", ocrMode)
	}

	visionMode := cfg.Enrich.Vision.Provider
	if visionOverride != "" {
		visionMode = visionOverride
	}
	var visionProv Provider
	switch strings.ToLower(visionMode) {
	case "vlm":
		script := cfg.Enrich.Vision.WorkerScript
		if script == "" {
			script = "./plugins/vision_worker/vlm_worker.py"
		}
		pyBin := cfg.Enrich.Vision.PythonBin
		if pyBin == "" {
			pyBin = cfg.Enrich.ASR.PythonBin
		}
		modelName := cfg.Enrich.Vision.Model
		if modelName == "" {
			modelName = "Qwen/Qwen2-VL-2B-Instruct"
		}
		dev := cfg.Enrich.Vision.Device
		if dev == "" {
			dev = "cuda"
		}
		visionProv = NewJSONLWorkerProvider("vlm", pyBin, script, []string{
			"--model", modelName,
			"--device", dev,
		})
	case "none", "":
		visionProv = nil
	default:
		return nil, fmt.Errorf("unknown vision provider %q (supported: vlm, none)", visionMode)
	}

	provs := make(map[string]Provider)
	if asrProv != nil {
		provs["asr"] = asrProv
		provs["video_asr"] = &VideoASRProvider{
			FFmpegBin: cfg.Enrich.Video.FFmpegBin,
			ASR:       asrProv,
		}
	}
	if ocrProv != nil {
		provs["ocr"] = ocrProv
	}
	if visionProv != nil {
		provs["vision"] = visionProv
		provs["video_vision"] = &VideoVisionProvider{
			FFmpegBin: cfg.Enrich.Video.FFmpegBin,
			Vision:    visionProv,
		}
	}
	if cfg.Enrich.Doc.Enabled {
		provs["doc"] = &BuiltinDocProvider{MaxChars: cfg.Enrich.Doc.MaxExtractChars}
	}
	return provs, nil
}
