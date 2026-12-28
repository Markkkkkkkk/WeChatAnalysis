package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Markkkkkkkk/WeChatAnalysis/internal/adapters"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/aiexport"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/config"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/demo"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/enrich"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/media"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/store"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/viewer"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cmd := os.Args[1]
	args := os.Args[2:]

	var err error
	switch cmd {
	case "init":
		err = cmdInit(args)
	case "demo-gen":
		err = cmdDemoGen(args)
	case "import":
		err = cmdImport(ctx, args)
	case "pull":
		err = cmdPull(ctx, args)
	case "enrich":
		err = cmdEnrich(ctx, args)
	case "render":
		err = cmdRender(args)
	case "serve":
		err = cmdServe(ctx, args)
	case "export-ai":
		err = cmdExportAI(args)
	case "status":
		err = cmdStatus(args)
	case "-h", "--help", "help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n\n", cmd)
		printUsage()
		os.Exit(1)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`wechat-analysis (WeChatAnalysis) — Pure-Go WeChat Archive, Search & AI Analysis CLI

Usage:
  wechat-analysis <command> [flags]

Commands:
  init        Initialize local data directories and config.local.yaml
  demo-gen    Generate a two-device sample dataset (phone + company_pc)
  import      Import and losslessly merge exports (ChatLab JSON/JSONL or Chatlog JSON)
  pull        Incrementally pull messages from a running sjzar/chatlog HTTP API
  enrich      Run crash-safe, resumable media enrichment (ASR / OCR / Doc)
  render      Incrementally render monthly offline HTML viewer (data/human_view/)
  serve       Start local HTTP server with SQLite FTS5 cross-month full-text search
  export-ai   Incrementally export AI-ready Markdown timelines, JSONL, and stats (--anonymize optional)
  status      Show archive summary, media disk usage, and enrichment progress`)
}

func openWorkspace(cfgPath string) (*config.Config, *store.Store, *media.Store, error) {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, nil, nil, err
	}
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return nil, nil, nil, err
	}
	ms, err := media.NewStore(cfg.MediaDir())
	if err != nil {
		st.Close()
		return nil, nil, nil, err
	}
	return cfg, st, ms, nil
}

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	cfgPath := fs.String("config", "config.local.yaml", "path to local config file")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg := config.DefaultConfig()
	if _, err := os.Stat(*cfgPath); os.IsNotExist(err) {
		if err := config.Save(*cfgPath, cfg); err != nil {
			return err
		}
		fmt.Printf("Created %s\n", *cfgPath)
	} else {
		var loadErr error
		cfg, loadErr = config.Load(*cfgPath)
		if loadErr != nil {
			return loadErr
		}
		fmt.Printf("Using existing %s\n", *cfgPath)
	}

	for _, dir := range []string{cfg.ImportsDir(), cfg.ArchiveDir(), cfg.MediaDir(), cfg.HumanViewDir(), cfg.AIReadyDir()} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()

	fmt.Printf("Initialized workspace at %s (SQLite WAL ready: %s)\n", cfg.DataDir, cfg.DBPath())
	return nil
}

func cmdDemoGen(args []string) error {
	fs := flag.NewFlagSet("demo-gen", flag.ExitOnError)
	cfgPath := fs.String("config", "config.local.yaml", "path to local config file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	summary, err := demo.Generate(cfg.ImportsDir())
	if err != nil {
		return err
	}
	fmt.Printf("Generated demo datasets:\n  - Phone (ChatLab JSONL):     %s\n  - Company PC (Chatlog JSON): %s\n",
		summary.PhoneDir, summary.CompanyPCDir)
	return nil
}

func cmdImport(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("import", flag.ExitOnError)
	cfgPath := fs.String("config", "config.local.yaml", "path to local config file")
	input := fs.String("input", "", "input file or directory path (required)")
	source := fs.String("source", "local", "source device label (e.g. phone, company_pc, home_pc)")
	format := fs.String("format", "auto", "format: auto|chatlab|chatlab-jsonl|chatlog|moect")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *input == "" {
		return fmt.Errorf("--input is required")
	}

	cfg, st, ms, err := openWorkspace(*cfgPath)
	if err != nil {
		return err
	}
	defer st.Close()

	res, err := adapters.IngestPath(ctx, cfg, st, ms, *input, *format, *source)
	if err != nil {
		return err
	}
	fmt.Printf("Import complete (%s from %s):\n  files=%d inserted=%d merged_updated=%d skipped=%d | media_added=%d media_deduped=%d tasks_queued=%d\n",
		*source, *input, res.FilesProcessed, res.Inserted, res.Updated, res.Skipped, res.MediaAdded, res.MediaDeduped, res.TasksQueued)
	return nil
}

func cmdPull(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pull", flag.ExitOnError)
	cfgPath := fs.String("config", "config.local.yaml", "path to local config file")
	baseURL := fs.String("url", "", "chatlog HTTP API base URL (defaults to config)")
	talker := fs.String("talker", "", "talker wxid or display name (required)")
	source := fs.String("source", "chatlog_api", "source device label")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *talker == "" {
		return fmt.Errorf("--talker is required")
	}

	cfg, st, ms, err := openWorkspace(*cfgPath)
	if err != nil {
		return err
	}
	defer st.Close()

	urlStr := *baseURL
	if urlStr == "" {
		urlStr = cfg.Adapters.Chatlog.BaseURL
	}

	var sinceTS int64
	if conv, err := st.GetConversation(*talker); err == nil && conv != nil {
		sinceTS = conv.LastMsgTS
	}

	ad, err := adapters.FetchFromChatlogAPI(ctx, urlStr, *talker, sinceTS, cfg.Adapters.Chatlog.TimeoutSec)
	if err != nil {
		return err
	}
	ad.SourceDevice = *source
	res, err := adapters.IngestAdapter(ctx, cfg, st, ms, ad, urlStr+"?talker="+*talker, *source)
	if err != nil {
		return err
	}
	fmt.Printf("Pull complete (%s from %s):\n  inserted=%d merged_updated=%d skipped=%d | media_added=%d media_deduped=%d\n",
		*talker, urlStr, res.Inserted, res.Updated, res.Skipped, res.MediaAdded, res.MediaDeduped)
	return nil
}

func cmdEnrich(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("enrich", flag.ExitOnError)
	cfgPath := fs.String("config", "config.local.yaml", "path to local config file")
	asrOverride := fs.String("asr", "", "override ASR provider: funasr|sherpa-onnx|faster-whisper|whispercpp|openai-api|mock|none")
	asrMode := fs.String("mode", "", "override FunASR mode: paraformer|sensevoice|hybrid")
	ocrOverride := fs.String("ocr", "", "override OCR provider: rapidocr|mock|none")
	visionOverride := fs.String("vision", "", "override Vision VLM provider: vlm|none")
	taskTypes := fs.String("types", "", "comma-separated task types (asr,ocr,vision,doc,video_asr,video_vision)")
	limit := fs.Int("limit", 0, "max number of tasks to process in this run (0 = all)")
	retryFailed := fs.Bool("retry-failed", false, "also retry previously failed tasks")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, st, ms, err := openWorkspace(*cfgPath)
	if err != nil {
		return err
	}
	defer st.Close()

	if *asrMode != "" {
		cfg.Enrich.ASR.Mode = *asrMode
	}
	if *ocrOverride != "" {
		cfg.Enrich.OCR.Provider = *ocrOverride
	}
	if *visionOverride != "" {
		cfg.Enrich.Vision.Provider = *visionOverride
	}
	if added, bfErr := st.BackfillMediaTasks(cfg); bfErr != nil {
		return fmt.Errorf("backfill media tasks: %w", bfErr)
	} else if added > 0 {
		fmt.Printf("Backfilled %d new media enrichment tasks\n", added)
	}
	provs, err := enrich.BuildProvidersWithVision(cfg, *asrOverride, *ocrOverride, *visionOverride)
	if err != nil {
		return err
	}
	defer func() {
		for _, p := range provs {
			if p != nil {
				_ = p.Close()
			}
		}
	}()

	var types []string
	if strings.TrimSpace(*taskTypes) != "" {
		for _, t := range strings.Split(*taskTypes, ",") {
			if s := strings.TrimSpace(t); s != "" {
				types = append(types, s)
			}
		}
	}

	summary, err := enrich.Run(ctx, st, ms, provs, enrich.RunOptions{
		TaskTypes:   types,
		RetryFailed: *retryFailed,
		MaxAttempts: cfg.Enrich.RetryLimit,
		Limit:       *limit,
		Out:         os.Stdout,
	})
	if err != nil {
		return err
	}
	fmt.Printf("Enrich summary: recovered_stale=%d queued=%d succeeded=%d failed=%d skipped=%d stopped_early=%v\n",
		summary.RecoveredStale, summary.TotalQueued, summary.Succeeded, summary.Failed, summary.SkippedNoProv, summary.StoppedEarly)
	return nil
}

func cmdRender(args []string) error {
	fs := flag.NewFlagSet("render", flag.ExitOnError)
	cfgPath := fs.String("config", "config.local.yaml", "path to local config file")
	force := fs.Bool("force", false, "re-render all months even if unchanged")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, st, _, err := openWorkspace(*cfgPath)
	if err != nil {
		return err
	}
	defer st.Close()

	res, err := viewer.RenderAll(cfg, st, *force)
	if err != nil {
		return err
	}
	fmt.Printf("Render complete: conversations=%d months_rendered=%d months_skipped=%d\n  Open: %s\n",
		res.Conversations, res.MonthsRendered, res.MonthsSkipped, filepath.Join(cfg.HumanViewDir(), "index.html"))
	return nil
}

func cmdServe(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	cfgPath := fs.String("config", "config.local.yaml", "path to local config file")
	addr := fs.String("addr", "", "listen address (default from config, e.g. 127.0.0.1:8080)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, st, _, err := openWorkspace(*cfgPath)
	if err != nil {
		return err
	}
	defer st.Close()

	listenAddr := *addr
	if listenAddr == "" {
		listenAddr = cfg.Serve.Addr
	}
	mux, err := viewer.NewServeMux(cfg, st)
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: listenAddr, Handler: mux}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	fmt.Printf("WeChat Archive FTS5 Server listening at http://%s (Ctrl+C to stop)\n", listenAddr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

func cmdExportAI(args []string) error {
	fs := flag.NewFlagSet("export-ai", flag.ExitOnError)
	cfgPath := fs.String("config", "config.local.yaml", "path to local config file")
	force := fs.Bool("force", false, "re-export all months even if unchanged")
	anonymize := fs.Bool("anonymize", false, "mask names/phones/emails/IDs/wxids and save reversible local map")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, st, _, err := openWorkspace(*cfgPath)
	if err != nil {
		return err
	}
	defer st.Close()

	res, err := aiexport.ExportAllWithOptions(cfg, st, aiexport.ExportOptions{
		Force:     *force,
		Anonymize: *anonymize,
	})
	if err != nil {
		return err
	}
	fmt.Printf("AI export complete: conversations=%d months_exported=%d months_skipped=%d anonymized=%v\n  Output: %s\n",
		res.Conversations, res.MonthsExported, res.MonthsSkipped, res.Anonymized, cfg.AIReadyDir())
	return nil
}

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	cfgPath := fs.String("config", "config.local.yaml", "path to local config file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, st, _, err := openWorkspace(*cfgPath)
	if err != nil {
		return err
	}
	defer st.Close()

	s, err := st.GetStatusSummary()
	if err != nil {
		return err
	}
	fmt.Printf("=== WeChat Archive Status (%s) ===\n", cfg.DBPath())
	fmt.Printf("Conversations : %d\n", len(s.Conversations))
	fmt.Printf("Total Messages: %d\n", s.TotalMessages)
	fmt.Printf("Unique Media  : %d files (%.2f MB)\n", s.TotalMedia, float64(s.TotalMediaSize)/(1024*1024))
	fmt.Printf("Media Tasks   : done=%d pending=%d running=%d failed=%d\n",
		s.TaskCounts["done"], s.TaskCounts["pending"], s.TaskCounts["running"], s.TaskCounts["failed"])
	if len(s.Conversations) > 0 {
		fmt.Println("\nConversations:")
		for _, c := range s.Conversations {
			last := "-"
			if c.LastMsgTS > 0 {
				last = time.Unix(c.LastMsgTS, 0).Format("2006-01-02 15:04:05")
			}
			fmt.Printf("  - %-22s | %-20s | %-7s | %5d msgs | last=%s\n", c.ID, c.Name, c.Kind, c.MessageCount, last)
		}
	}
	if len(s.RecentRuns) > 0 {
		fmt.Println("\nRecent Sync Runs:")
		for _, r := range s.RecentRuns {
			fmt.Printf("  #%d [%s / %s] +%d ~%d =%d (media +%d dedup %d)\n",
				r.ID, r.SourceDevice, r.Adapter, r.Inserted, r.Updated, r.Skipped, r.MediaAdded, r.MediaDeduped)
		}
	}
	return nil
}
