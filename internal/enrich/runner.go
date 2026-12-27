package enrich

import (
	"context"
	"fmt"
	"io"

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

// Run executes pending/failed media enrichment tasks with crash-safe per-item checkpointing.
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

	for i, task := range tasks {
		select {
		case <-ctx.Done():
			summary.StoppedEarly = true
			return summary, nil
		default:
		}

		prov, ok := providers[task.TaskType]
		if !ok || prov == nil {
			summary.SkippedNoProv++
			continue
		}

		if err := st.MarkTaskRunning(task.MediaSHA256, task.TaskType, prov.Name()); err != nil {
			return summary, fmt.Errorf("mark task running: %w", err)
		}

		if opts.BeforeProcessHook != nil {
			if err := opts.BeforeProcessHook(task); err != nil {
				summary.StoppedEarly = true
				return summary, err
			}
		}

		filePath := ms.ResolvePath(task.MediaRelPath)
		res, procErr := prov.Process(ctx, filePath, task.MediaOrigName)
		if procErr != nil {
			_ = st.FailTask(task.MediaSHA256, task.TaskType, prov.Name(), procErr.Error())
			summary.Failed++
			if opts.Out != nil {
				fmt.Fprintf(opts.Out, "[%d/%d] %s FAILED (%s): %v\n", i+1, len(tasks), task.TaskType, task.MediaOrigName, procErr)
			}
			continue
		}

		if err := st.CompleteTask(task.MediaSHA256, task.TaskType, prov.Name(), res.Text, res.JSON); err != nil {
			return summary, fmt.Errorf("complete task: %w", err)
		}
		summary.Succeeded++
		if opts.Out != nil {
			fmt.Fprintf(opts.Out, "[%d/%d] %s done (%s)\n", i+1, len(tasks), task.TaskType, task.MediaOrigName)
		}
	}

	return summary, nil
}
