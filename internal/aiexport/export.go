package aiexport

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Markkkkkkkk/WeChatAnalysis/internal/config"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/model"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/store"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/viewer"
)

type ExportOptions struct {
	Force     bool
	Anonymize bool
}

type ExportResult struct {
	Conversations  int
	MonthsExported int
	MonthsSkipped  int
	Anonymized     bool
}

type ConversationStats struct {
	ConversationID       string           `json:"conversation_id"`
	ConversationName     string           `json:"conversation_name"`
	Kind                 string           `json:"kind"`
	TotalMessages        int              `json:"total_messages"`
	FirstMessageTime     string           `json:"first_message_time,omitempty"`
	LastMessageTime      string           `json:"last_message_time,omitempty"`
	MessagesBySender     map[string]int   `json:"messages_by_sender"`
	MessagesByType       map[string]int   `json:"messages_by_type"`
	MessagesByMonth      map[string]int   `json:"messages_by_month"`
	HourlyActivity       [24]int          `json:"hourly_activity"`
	MedianReplySec       float64          `json:"median_reply_sec"`
	MeanReplySec         float64          `json:"mean_reply_sec"`
	EnrichedVoiceCount   int              `json:"enriched_voice_count"`
	EnrichedImageCount   int              `json:"enriched_image_count"`
	EnrichedDocCount     int              `json:"enriched_doc_count"`
	GeneratedAt          string           `json:"generated_at"`
}

func ExportAll(cfg *config.Config, st *store.Store, force bool) (*ExportResult, error) {
	return ExportAllWithOptions(cfg, st, ExportOptions{Force: force, Anonymize: false})
}

func ExportAllWithOptions(cfg *config.Config, st *store.Store, opts ExportOptions) (*ExportResult, error) {
	outRoot := cfg.AIReadyDir()
	if err := os.MkdirAll(outRoot, 0o755); err != nil {
		return nil, fmt.Errorf("create ai_ready dir: %w", err)
	}

	convs, err := st.ListConversations()
	if err != nil {
		return nil, err
	}

	anon := NewAnonymizer(opts.Anonymize)
	res := &ExportResult{Conversations: len(convs), Anonymized: opts.Anonymize}
	for _, conv := range convs {
		months, err := st.ListConversationMonths(conv.ID)
		if err != nil {
			return nil, err
		}
		slug := viewer.SafeSlug(conv.ID)
		convDir := filepath.Join(outRoot, slug)
		monthsDir := filepath.Join(convDir, "months")
		if err := os.MkdirAll(monthsDir, 0o755); err != nil {
			return nil, err
		}

		convDisplayName := conv.Name
		if opts.Anonymize {
			convDisplayName = anon.MaskSender(conv.Name, false)
		}

		stats := ConversationStats{
			ConversationID:   conv.ID,
			ConversationName: convDisplayName,
			Kind:             conv.Kind,
			MessagesBySender: make(map[string]int),
			MessagesByType:   make(map[string]int),
			MessagesByMonth:  make(map[string]int),
			GeneratedAt:      time.Now().Format(time.RFC3339),
		}
		var replyLatencies []float64
		var prevSender string
		var prevTS int64
		var firstTS, lastTS int64
		var allMsgs []model.EnrichedMessage

		for _, month := range months {
			msgs, err := st.QueryMessagesByMonth(conv.ID, month)
			if err != nil {
				return nil, err
			}
			if opts.Anonymize {
				for i := range msgs {
					msgs[i].SenderName = anon.MaskSender(msgs[i].SenderName, msgs[i].IsSelf)
					msgs[i].SenderID = anon.MaskText(msgs[i].SenderID)
					msgs[i].Content = anon.MaskText(msgs[i].Content)
					msgs[i].ASRText = anon.MaskText(msgs[i].ASRText)
					msgs[i].OCRText = anon.MaskText(msgs[i].OCRText)
					msgs[i].VisionText = anon.MaskText(msgs[i].VisionText)
					msgs[i].DocText = anon.MaskText(msgs[i].DocText)
					msgs[i].VideoASRText = anon.MaskText(msgs[i].VideoASRText)
					msgs[i].VideoVisionText = anon.MaskText(msgs[i].VideoVisionText)
				}
			}
			allMsgs = append(allMsgs, msgs...)
			stats.MessagesByMonth[month] = len(msgs)
			for _, m := range msgs {
				stats.TotalMessages++
				stats.MessagesBySender[m.SenderName]++
				stats.MessagesByType[m.Type]++
				if m.ASRText != "" {
					stats.EnrichedVoiceCount++
				}
				if m.OCRText != "" || m.VisionText != "" {
					stats.EnrichedImageCount++
				}
				if m.DocText != "" {
					stats.EnrichedDocCount++
				}
				if firstTS == 0 || m.Timestamp < firstTS {
					firstTS = m.Timestamp
				}
				if m.Timestamp > lastTS {
					lastTS = m.Timestamp
				}
				t := time.Unix(m.Timestamp, 0)
				stats.HourlyActivity[t.Hour()]++
				if prevSender != "" && prevSender != m.SenderID && m.Timestamp >= prevTS {
					delta := float64(m.Timestamp - prevTS)
					if delta <= 6*3600 { // ignore multi-day gaps
						replyLatencies = append(replyLatencies, delta)
					}
				}
				prevSender = m.SenderID
				prevTS = m.Timestamp
			}

			hash, err := st.GetMonthContentHash(conv.ID, month)
			if err != nil {
				return nil, err
			}
			if opts.Anonymize {
				hash += "|anon=1"
			}
			monthPath := filepath.Join(monthsDir, month+".md")
			if !opts.Force {
				prevHash, err := st.GetRenderState("ai_export", conv.ID, month)
				if err != nil {
					return nil, err
				}
				if prevHash == hash {
					if _, statErr := os.Stat(monthPath); statErr == nil {
						res.MonthsSkipped++
						continue
					}
				}
			}

			convForMD := conv
			convForMD.Name = convDisplayName
			if err := writeMonthMarkdown(monthPath, convForMD, month, msgs, cfg); err != nil {
				return nil, err
			}
			if err := st.SetRenderState("ai_export", conv.ID, month, hash); err != nil {
				return nil, err
			}
			res.MonthsExported++
		}

		if firstTS > 0 {
			stats.FirstMessageTime = time.Unix(firstTS, 0).Format("2006-01-02 15:04:05")
		}
		if lastTS > 0 {
			stats.LastMessageTime = time.Unix(lastTS, 0).Format("2006-01-02 15:04:05")
		}
		stats.MeanReplySec, stats.MedianReplySec = summarizeLatencies(replyLatencies)

		if err := writeJSONL(filepath.Join(convDir, "enriched.jsonl"), allMsgs); err != nil {
			return nil, err
		}
		statsBytes, _ := json.MarshalIndent(stats, "", "  ")
		if err := os.WriteFile(filepath.Join(convDir, "stats.json"), statsBytes, 0o644); err != nil {
			return nil, err
		}
		if err := writeReadmeIndex(filepath.Join(convDir, "README_INDEX.md"), stats, months); err != nil {
			return nil, err
		}
	}
	if opts.Anonymize {
		if err := anon.SaveMap(filepath.Join(outRoot, "_anonymize_map.local.json")); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func writeMonthMarkdown(path string, conv model.Conversation, month string, msgs []model.EnrichedMessage, cfg *config.Config) error {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# %s — %s\n\n", conv.Name, month)
	fmt.Fprintf(&sb, "- Conversation ID: `%s`\n- Messages: %d\n\n---\n\n", conv.ID, len(msgs))

	lastDay := ""
	for _, m := range msgs {
		t := time.Unix(m.Timestamp, 0)
		day := t.Format("2006-01-02")
		if day != lastDay {
			fmt.Fprintf(&sb, "## %s\n\n", day)
			lastDay = day
		}
		tsStr := t.Format("15:04:05")
		role := m.SenderName
		if m.IsSelf && m.SenderName != "我" && m.SenderName != "[SELF]" {
			role += " (我)"
		}

		mediaNote := ""
		if cfg.ExportAI.IncludeMediaPaths && m.MediaRelPath != "" {
			mediaNote = fmt.Sprintf(" (`archive/media/%s`)", filepath.ToSlash(m.MediaRelPath))
		}

		switch m.Type {
		case model.MsgVoice:
			dur := ""
			if m.MediaDurationSec > 0 {
				dur = fmt.Sprintf(" %ds", m.MediaDurationSec)
			}
			body := m.ASRText
			if body == "" {
				body = "(未转写)"
			}
			fmt.Fprintf(&sb, "- **%s** `%s` [语音%s | 转写]: %s%s\n", role, tsStr, dur, body, mediaNote)
		case model.MsgImage:
			var parts []string
			if m.OCRText != "" {
				parts = append(parts, m.OCRText)
			}
			if m.VisionText != "" {
				parts = append(parts, m.VisionText)
			}
			body := strings.Join(parts, " | ")
			if body == "" {
				body = m.Content
			}
			if body == "" {
				body = "(未识别)"
			}
			fmt.Fprintf(&sb, "- **%s** `%s` [图片 | 识别]: %s%s\n", role, tsStr, body, mediaNote)
		case model.MsgSticker:
			if m.VisionText != "" {
				fmt.Fprintf(&sb, "- **%s** `%s` [表情包]: %s%s\n", role, tsStr, m.VisionText, mediaNote)
			} else {
				fmt.Fprintf(&sb, "- **%s** `%s`: %s%s\n", role, tsStr, strings.ReplaceAll(m.Content, "\n", " "), mediaNote)
			}
		case model.MsgVideo:
			var parts []string
			if m.VideoVisionText != "" {
				parts = append(parts, m.VideoVisionText)
			}
			if m.VideoASRText != "" {
				parts = append(parts, "音轨:"+m.VideoASRText)
			}
			body := strings.Join(parts, " | ")
			if body == "" {
				body = "(未解析)"
			}
			fmt.Fprintf(&sb, "- **%s** `%s` [视频 | 解析]: %s%s\n", role, tsStr, body, mediaNote)
		case model.MsgFile:
			excerpt := truncateRunes(strings.ReplaceAll(m.DocText, "\n", " "), cfg.ExportAI.MaxInlineDocChars)
			if excerpt == "" {
				excerpt = "(无文本摘要)"
			}
			fmt.Fprintf(&sb, "- **%s** `%s` [文件: %s | 摘要]: %s%s\n", role, tsStr, m.MediaOrigName, excerpt, mediaNote)
		default:
			prefix := ""
			if m.ReplyToID != "" {
				prefix = fmt.Sprintf("[回复 %s] ", m.ReplyToID)
			}
			fmt.Fprintf(&sb, "- **%s** `%s`: %s%s\n", role, tsStr, prefix, strings.ReplaceAll(m.Content, "\n", " "))
		}
	}
	return os.WriteFile(path, []byte(sb.String()), 0o644)
}

func writeJSONL(path string, msgs []model.EnrichedMessage) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	for _, m := range msgs {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if _, err := w.Write(b); err != nil {
			return err
		}
		if err := w.WriteByte('\n'); err != nil {
			return err
		}
	}
	return w.Flush()
}

func writeReadmeIndex(path string, stats ConversationStats, months []string) error {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# AI 分析索引：%s\n\n", stats.ConversationName)
	fmt.Fprintf(&sb, "- 会话 ID：`%s` (%s)\n", stats.ConversationID, stats.Kind)
	fmt.Fprintf(&sb, "- 时间范围：%s ~ %s\n", stats.FirstMessageTime, stats.LastMessageTime)
	fmt.Fprintf(&sb, "- 消息总数：%d（已转写语音：%d，已 OCR 图片：%d，已解析文件：%d）\n",
		stats.TotalMessages, stats.EnrichedVoiceCount, stats.EnrichedImageCount, stats.EnrichedDocCount)
	fmt.Fprintf(&sb, "- 平均回复耗时：%.1f 秒（中位数：%.1f 秒）\n\n", stats.MeanReplySec, stats.MedianReplySec)

	sb.WriteString("## 按月对话时间线（供 AI 分片读取）\n\n")
	for _, m := range months {
		fmt.Fprintf(&sb, "- [%s](months/%s.md)（%d 条消息）\n", m, m, stats.MessagesByMonth[m])
	}
	sb.WriteString("\n## 发言统计\n\n")
	for sender, cnt := range stats.MessagesBySender {
		fmt.Fprintf(&sb, "- %s：%d 条\n", sender, cnt)
	}
	return os.WriteFile(path, []byte(sb.String()), 0o644)
}

func summarizeLatencies(vals []float64) (mean, median float64) {
	if len(vals) == 0 {
		return 0, 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	mean = sum / float64(len(vals))
	sorted := append([]float64(nil), vals...)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 1 {
		median = sorted[mid]
	} else {
		median = (sorted[mid-1] + sorted[mid]) / 2
	}
	return mean, median
}

func truncateRunes(s string, max int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= max {
		return string(r)
	}
	return string(r[:max]) + "..."
}
