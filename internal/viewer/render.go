package viewer

import (
	"embed"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Markkkkkkkk/WeChatAnalysis/internal/config"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/model"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/store"
)

//go:embed templates/*
var templateFS embed.FS

var nonSafeSlugRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

type RenderResult struct {
	Conversations int
	MonthsRendered int
	MonthsSkipped  int
}

type indexConvView struct {
	ID           string
	Name         string
	Kind         string
	Slug         string
	MessageCount int64
	Months       []string
}

type indexPageData struct {
	Title         string
	GeneratedAt   string
	Conversations []indexConvView
}

type msgView struct {
	model.EnrichedMessage
	TimeFormatted  string
	MediaURL       string
	MediaSizeHuman string
	SearchBlob     string
}

type monthPageData struct {
	ConvID          string
	ConvName        string
	Month           string
	AllMonths       []string
	ShowTranscripts bool
	Messages        []msgView
}

func SafeSlug(id string) string {
	s := nonSafeSlugRe.ReplaceAllString(strings.TrimSpace(id), "_")
	s = strings.Trim(s, "._-")
	if s == "" {
		return "conversation"
	}
	return s
}

func RenderAll(cfg *config.Config, st *store.Store, force bool) (*RenderResult, error) {
	outDir := cfg.HumanViewDir()
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, fmt.Errorf("create human_view dir: %w", err)
	}

	indexTmpl, err := template.ParseFS(templateFS, "templates/index.html.tmpl")
	if err != nil {
		return nil, fmt.Errorf("parse index template: %w", err)
	}
	monthTmpl, err := template.ParseFS(templateFS, "templates/month.html.tmpl")
	if err != nil {
		return nil, fmt.Errorf("parse month template: %w", err)
	}

	convs, err := st.ListConversations()
	if err != nil {
		return nil, err
	}

	res := &RenderResult{Conversations: len(convs)}
	indexData := indexPageData{
		Title:       cfg.Render.Title,
		GeneratedAt: time.Now().Format("2006-01-02 15:04:05"),
	}

	mediaAbsRoot, err := filepath.Abs(cfg.MediaDir())
	if err != nil {
		mediaAbsRoot = cfg.MediaDir()
	}

	for _, conv := range convs {
		months, err := st.ListConversationMonths(conv.ID)
		if err != nil {
			return nil, err
		}
		slug := SafeSlug(conv.ID)
		convDir := filepath.Join(outDir, slug)
		if err := os.MkdirAll(convDir, 0o755); err != nil {
			return nil, err
		}
		convAbsDir, err := filepath.Abs(convDir)
		if err != nil {
			convAbsDir = convDir
		}

		indexData.Conversations = append(indexData.Conversations, indexConvView{
			ID:           conv.ID,
			Name:         conv.Name,
			Kind:         conv.Kind,
			Slug:         slug,
			MessageCount: conv.MessageCount,
			Months:       months,
		})

		for _, month := range months {
			hash, err := st.GetMonthContentHash(conv.ID, month)
			if err != nil {
				return nil, err
			}
			// Include month list in hash so navigation dropdown stays fresh when new months appear.
			combinedHash := hash + "|months:" + strings.Join(months, ",")
			outPath := filepath.Join(convDir, month+".html")

			if !force {
				prevHash, err := st.GetRenderState("human_view", conv.ID, month)
				if err != nil {
					return nil, err
				}
				if prevHash == combinedHash {
					if _, statErr := os.Stat(outPath); statErr == nil {
						res.MonthsSkipped++
						continue
					}
				}
			}

			msgs, err := st.QueryMessagesByMonth(conv.ID, month)
			if err != nil {
				return nil, err
			}
			views := make([]msgView, 0, len(msgs))
			for _, m := range msgs {
				mediaURL := ""
				if m.MediaRelPath != "" {
					mediaTarget := filepath.Join(mediaAbsRoot, filepath.FromSlash(m.MediaRelPath))
					if rel, relErr := filepath.Rel(convAbsDir, mediaTarget); relErr == nil {
						mediaURL = filepath.ToSlash(rel)
					} else {
						mediaURL = filepath.ToSlash(filepath.Join("..", "..", "archive", "media", filepath.FromSlash(m.MediaRelPath)))
					}
				}
				searchBlob := strings.Join([]string{m.SenderName, m.Content, m.ASRText, m.OCRText, m.VisionText, m.DocText, m.VideoASRText, m.VideoVisionText, m.MediaOrigName}, " ")
				views = append(views, msgView{
					EnrichedMessage: m,
					TimeFormatted:   time.Unix(m.Timestamp, 0).Format("2006-01-02 15:04:05"),
					MediaURL:        mediaURL,
					MediaSizeHuman:  humanBytes(m.MediaSizeBytes),
					SearchBlob:      searchBlob,
				})
			}

			page := monthPageData{
				ConvID:          conv.ID,
				ConvName:        conv.Name,
				Month:           month,
				AllMonths:       months,
				ShowTranscripts: cfg.Render.ShowTranscriptsByDefault,
				Messages:        views,
			}

			if err := writeTemplateAtomically(outPath, monthTmpl, page); err != nil {
				return nil, err
			}
			if err := st.SetRenderState("human_view", conv.ID, month, combinedHash); err != nil {
				return nil, err
			}
			res.MonthsRendered++
		}
	}

	indexPath := filepath.Join(outDir, "index.html")
	if err := writeTemplateAtomically(indexPath, indexTmpl, indexData); err != nil {
		return nil, err
	}
	return res, nil
}

func writeTemplateAtomically(dstPath string, tmpl *template.Template, data any) error {
	tmpPath := fmt.Sprintf("%s.tmp.%d", dstPath, time.Now().UnixNano())
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if err := tmpl.Execute(f, data); err != nil {
		f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, dstPath)
}

func humanBytes(b int64) string {
	if b < 1024 {
		return fmt.Sprintf("%d B", b)
	}
	kb := float64(b) / 1024
	if kb < 1024 {
		return fmt.Sprintf("%.1f KB", kb)
	}
	mb := kb / 1024
	if mb < 1024 {
		return fmt.Sprintf("%.1f MB", mb)
	}
	return fmt.Sprintf("%.2f GB", mb/1024)
}
