package enrich

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/Markkkkkkkk/WeChatAnalysis/internal/media"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/model"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/store"
)

type RunOptions struct {
	TaskTypes   []string
	RetryFailed bool
	MaxAttempts int
	Limit       int
	Out         io.Writer
	// Optional test hook invoked right after MarkTaskRunning and before Provider.Process.
	BeforeProcessHook func(task model.MediaTask) error
}

type RunSummary struct {
	RecoveredStale int64
	TotalQueued    int
	Succeeded      int
	Failed         int
	SkippedNoProv  int
	StoppedEarly   bool
}

func maybeQueueVisionFromOCR(st *store.Store, providers map[string]Provider, sha256Hex, resultJSON string) {
	if _, hasVision := providers[model.TaskVision]; !hasVision || resultJSON == "" {
		return
	}
	var meta struct {
		NeedsVision bool `json:"needs_vision"`
	}
	if json.Unmarshal([]byte(resultJSON), &meta) == nil && meta.NeedsVision {
		_ = st.EnsureMediaTask(sha256Hex, model.TaskVision)
	}
}

func buildBatchItem(st *store.Store, ms *media.Store, t model.MediaTask) BatchItem {
	item := BatchItem{
		FilePath: ms.ResolvePath(t.MediaRelPath),
		OrigName: t.MediaOrigName,
	}
	if t.TaskType == model.TaskVision || t.TaskType == model.TaskVideoVision {
		ctxStr, ocrHint, msgType := st.GetMediaContext(t.MediaSHA256)
		item.Context = ctxStr
		item.OCRHint = ocrHint
		if t.TaskType == model.TaskVideoVision {
			item.Kind = "video_grid"
		} else if msgType == model.MsgSticker {
			item.Kind = "sticker"
		} else {
			item.Kind = "image"
		}
	}
	return item
}

// Run executes pending/failed media enrichment tasks with crash-safe checkpointing.
func Run(
	ctx context.Context,
	st *store.Store,
	ms *media.Store,
	providers map[string]Provider,
	opts RunOptions,
) (*RunSummary, error) {
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = 3
	}
	summary := &RunSummary{}

	recovered, err := st.ResetStaleRunningTasks()
	if err != nil {
		return nil, fmt.Errorf("reset stale running tasks: %w", err)
	}
	summary.RecoveredStale = recovered

	tasks, err := st.ListPendingTasks(opts.TaskTypes, opts.RetryFailed, opts.MaxAttempts, opts.Limit)
	if err != nil {
		return nil, fmt.Errorf("list pending tasks: %w", err)
	}
	summary.TotalQueued = len(tasks)

	for i := 0; i < len(tasks); {
		select {
		case <-ctx.Done():
			summary.StoppedEarly = true
			return summary, nil
		default:
		}

		task := tasks[i]
		prov, ok := providers[task.TaskType]
		if !ok || prov == nil {
			summary.SkippedNoProv++
			i++
			continue
		}

		// Use batch inference when supported and no per-item test hook is active.
		if bp, isBatch := prov.(BatchProvider); isBatch && bp.BatchSize() > 1 && opts.BeforeProcessHook == nil {
			maxChunk := bp.BatchSize()
			end := i + 1
			for end < len(tasks) && end-i < maxChunk && tasks[end].TaskType == task.TaskType {
				end++
			}
			chunk := tasks[i:end]
			if len(chunk) > 1 {
				items := make([]BatchItem, len(chunk))
				for j, t := range chunk {
					if err := st.MarkTaskRunning(t.MediaSHA256, t.TaskType, prov.Name()); err != nil {
						return nil, fmt.Errorf("mark task running: %w", err)
					}
					items[j] = buildBatchItem(st, ms, t)
				}
				tStart := time.Now()
				results, batchErr := bp.ProcessBatch(ctx, items)
				elapsed := time.Since(tStart)
				if batchErr != nil {
					for j, t := range chunk {
						_ = st.FailTask(t.MediaSHA256, t.TaskType, prov.Name(), batchErr.Error())
						summary.Failed++
						if opts.Out != nil {
							fmt.Fprintf(opts.Out, "[%d/%d] %s FAILED (%s): %v\n", i+j+1, len(tasks), t.TaskType, t.MediaOrigName, batchErr)
						}
					}
				} else {
					for j, t := range chunk {
						r := results[j]
						if r.Err != nil {
							_ = st.FailTask(t.MediaSHA256, t.TaskType, prov.Name(), r.Err.Error())
							summary.Failed++
							if opts.Out != nil {
								fmt.Fprintf(opts.Out, "[%d/%d] %s FAILED (%s): %v\n", i+j+1, len(tasks), t.TaskType, t.MediaOrigName, r.Err)
							}
							continue
						}
						if err := st.CompleteTask(t.MediaSHA256, t.TaskType, prov.Name(), r.Result.Text, r.Result.JSON); err != nil {
							return nil, fmt.Errorf("complete task: %w", err)
						}
						if t.TaskType == model.TaskOCR {
							maybeQueueVisionFromOCR(st, providers, t.MediaSHA256, r.Result.JSON)
						}
						summary.Succeeded++
					}
					if opts.Out != nil {
						fmt.Fprintf(opts.Out, "[%d-%d/%d] %s batch=%d done [%.2fs, %.2fs/item]\n",
							i+1, end, len(tasks), task.TaskType, len(chunk), elapsed.Seconds(), elapsed.Seconds()/float64(len(chunk)))
					}
				}
				i = end
				continue
			}
		}

		if err := st.MarkTaskRunning(task.MediaSHA256, task.TaskType, prov.Name()); err != nil {
			return nil, fmt.Errorf("mark task running: %w", err)
		}

		if opts.BeforeProcessHook != nil {
			if err := opts.BeforeProcessHook(task); err != nil {
				summary.StoppedEarly = true
				return summary, err
			}
		}

		tStart := time.Now()
		item := buildBatchItem(st, ms, task)
		var res *Result
		var procErr error
		if cp, ok := prov.(ContextProvider); ok && (task.TaskType == model.TaskVision || task.TaskType == model.TaskVideoVision) {
			res, procErr = cp.ProcessWithContext(ctx, item)
		} else {
			res, procErr = prov.Process(ctx, item.FilePath, item.OrigName)
		}
		elapsed := time.Since(tStart)
		if procErr != nil {
			_ = st.FailTask(task.MediaSHA256, task.TaskType, prov.Name(), procErr.Error())
			summary.Failed++
			if opts.Out != nil {
				fmt.Fprintf(opts.Out, "[%d/%d] %s FAILED (%s): %v\n", i+1, len(tasks), task.TaskType, task.MediaOrigName, procErr)
			}
			i++
			continue
		}

		if err := st.CompleteTask(task.MediaSHA256, task.TaskType, prov.Name(), res.Text, res.JSON); err != nil {
			return nil, fmt.Errorf("complete task: %w", err)
		}
		if task.TaskType == model.TaskOCR {
			maybeQueueVisionFromOCR(st, providers, task.MediaSHA256, res.JSON)
		}
		summary.Succeeded++
		if opts.Out != nil {
			fmt.Fprintf(opts.Out, "[%d/%d] %s done (%s) [%.2fs]\n", i+1, len(tasks), task.TaskType, task.MediaOrigName, elapsed.Seconds())
		}
		i++
	}

	return summary, nil
}
