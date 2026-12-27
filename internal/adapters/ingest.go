package adapters

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Markkkkkkkk/WeChatAnalysis/internal/config"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/media"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/model"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/store"
)

const defaultBatchSize = 500

type IngestResult struct {
	FilesProcessed int
	Inserted       int64
	Updated        int64
	Skipped        int64
	MediaAdded     int64
	MediaDeduped   int64
	TasksQueued    int64
}

// IngestPath imports either a single file or all JSON/JSONL files in a directory.
func IngestPath(
	ctx context.Context,
	cfg *config.Config,
	st *store.Store,
	ms *media.Store,
	inputPath string,
	format string,
	sourceDevice string,
) (*IngestResult, error) {
	info, err := os.Stat(inputPath)
	if err != nil {
		return nil, fmt.Errorf("stat input %s: %w", inputPath, err)
	}
	var files []string
	if info.IsDir() {
		entries, err := os.ReadDir(inputPath)
		if err != nil {
			return nil, fmt.Errorf("read dir %s: %w", inputPath, err)
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(e.Name()))
			if ext == ".jsonl" || ext == ".json" {
				files = append(files, filepath.Join(inputPath, e.Name()))
			}
		}
		sort.Strings(files)
		if len(files) == 0 {
			return nil, fmt.Errorf("no .json or .jsonl files found in %s", inputPath)
		}
	} else {
		files = []string{inputPath}
	}

	total := &IngestResult{}
	for _, f := range files {
		detFmt := format
		if detFmt == "" || detFmt == FormatAuto {
			detFmt, err = DetectFileFormat(f)
			if err != nil {
				return nil, err
			}
		}
		var ad Adapter
		switch detFmt {
		case FormatChatLab:
			ad = &ChatLabAdapter{FilePath: f, IsJSONL: false, SourceDevice: sourceDevice}
		case FormatChatLabJSONL:
			ad = &ChatLabAdapter{FilePath: f, IsJSONL: true, SourceDevice: sourceDevice}
		case FormatChatlog:
			ad = &ChatlogAdapter{FilePath: f, SourceDevice: sourceDevice}
		default:
			return nil, fmt.Errorf("unsupported format %q", detFmt)
		}

		res, err := IngestAdapter(ctx, cfg, st, ms, ad, f, sourceDevice)
		if err != nil {
			return nil, err
		}
		total.FilesProcessed++
		total.Inserted += res.Inserted
		total.Updated += res.Updated
		total.Skipped += res.Skipped
		total.MediaAdded += res.MediaAdded
		total.MediaDeduped += res.MediaDeduped
		total.TasksQueued += res.TasksQueued
	}
	return total, nil
}

// IngestAdapter runs streaming ingestion from any Adapter into SQLite + content-addressed media store.
func IngestAdapter(
	ctx context.Context,
	cfg *config.Config,
	st *store.Store,
	ms *media.Store,
	ad Adapter,
	inputLabel string,
	sourceDevice string,
) (*IngestResult, error) {
	startedAt := time.Now().Unix()
	res := &IngestResult{}
	batch := make([]model.Message, 0, defaultBatchSize)

	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		ins, upd, skip, err := st.UpsertMessagesBatch(ctx, batch)
		if err != nil {
			return err
		}
		res.Inserted += ins
		res.Updated += upd
		res.Skipped += skip
		batch = batch[:0]
		return nil
	}

	err := ad.Stream(ctx,
		func(conv model.Conversation, members []model.Member) error {
			if err := st.UpsertConversation(conv); err != nil {
				return err
			}
			for i := range members {
				if cfg.IsSelf(members[i].ID) {
					members[i].IsSelf = true
				}
			}
			return st.UpsertMembers(members)
		},
		func(pm ParsedMessage) error {
			if pm.LocalMediaPath != "" {
				if _, statErr := os.Stat(pm.LocalMediaPath); statErr == nil {
					kind := mediaKindForMsgType(pm.Message.Type)
					asset, deduped, err := ms.IngestFile(pm.LocalMediaPath, kind, pm.OrigMediaName, pm.Message.MediaDurationSec)
					if err != nil {
						return err
					}
					if err := st.RegisterMediaAsset(asset); err != nil {
						return err
					}
					if deduped {
						res.MediaDeduped++
					} else {
						res.MediaAdded++
					}
					pm.Message.MediaSHA256 = asset.SHA256
					pm.Message.MediaRelPath = asset.RelPath

					// Queue appropriate enrichment task (idempotent: skips if already exists)
					if taskType := taskTypeForAsset(cfg, pm.Message.Type, asset); taskType != "" {
						if err := st.EnsureMediaTask(asset.SHA256, taskType); err != nil {
							return err
						}
						res.TasksQueued++
					}
				}
			}
			batch = append(batch, pm.Message)
			if len(batch) >= defaultBatchSize {
				return flush()
			}
			return nil
		},
	)
	if err != nil {
		return nil, err
	}
	if err := flush(); err != nil {
		return nil, err
	}

	_ = st.RecordSyncRun(model.SyncRun{
		SourceDevice: sourceDevice,
		Adapter:      ad.Name(),
		InputPath:    inputLabel,
		Inserted:     res.Inserted,
		Updated:      res.Updated,
		Skipped:      res.Skipped,
		MediaAdded:   res.MediaAdded,
		MediaDeduped: res.MediaDeduped,
		StartedAt:    startedAt,
		FinishedAt:   time.Now().Unix(),
	})

	return res, nil
}

func mediaKindForMsgType(msgType string) string {
	switch msgType {
	case model.MsgImage, model.MsgSticker:
		return "images"
	case model.MsgVoice:
		return "voices"
	case model.MsgVideo:
		return "videos"
	case model.MsgFile:
		return "files"
	default:
		return "other"
	}
}

func taskTypeForAsset(cfg *config.Config, msgType string, asset *model.MediaAsset) string {
	switch msgType {
	case model.MsgVoice:
		return model.TaskASR
	case model.MsgImage:
		if cfg.Enrich.OCR.Provider != "" && cfg.Enrich.OCR.Provider != "none" {
			if asset.SizeBytes >= cfg.Enrich.OCR.MinImageBytes || cfg.Enrich.OCR.Provider == "mock" {
				return model.TaskOCR
			}
		}
		return ""
	case model.MsgFile:
		if cfg.Enrich.Doc.Enabled {
			return model.TaskDoc
		}
		return ""
	case model.MsgVideo:
		return model.TaskVideoASR
	default:
		return ""
	}
}
