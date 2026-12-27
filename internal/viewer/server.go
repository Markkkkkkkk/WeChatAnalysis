package viewer

import (
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"path/filepath"
	"strconv"
	"time"

	"github.com/Markkkkkkkk/WeChatAnalysis/internal/config"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/model"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/store"
)

type searchAPIItem struct {
	ConversationID string `json:"conversation_id"`
	ServerID       string `json:"server_id"`
	Timestamp      int64  `json:"timestamp"`
	TimeFormatted  string `json:"time_formatted"`
	Month          string `json:"month"`
	SenderName     string `json:"sender_name"`
	Type           string `json:"type"`
	Content        string `json:"content"`
	SourceDevice   string `json:"source_device"`
	MediaURL       string `json:"media_url,omitempty"`
	MediaOrigName  string `json:"media_orig_name,omitempty"`
	ASRText        string `json:"asr_text,omitempty"`
	OCRText        string `json:"ocr_text,omitempty"`
	DocText        string `json:"doc_text,omitempty"`
	VideoASRText   string `json:"video_asr_text,omitempty"`
	MonthViewURL   string `json:"month_view_url"`
}

// NewServeMux builds the HTTP handler for `wechat-archive serve` (FTS5 global search + media + static human_view).
func NewServeMux(cfg *config.Config, st *store.Store) (http.Handler, error) {
	if err := st.EnsureFTSPopulated(); err != nil {
		return nil, fmt.Errorf("ensure fts index: %w", err)
	}
	searchTmpl, err := template.ParseFS(templateFS, "templates/search.html.tmpl")
	if err != nil {
		return nil, fmt.Errorf("parse search template: %w", err)
	}

	mux := http.NewServeMux()
	mux.Handle("/view/", http.StripPrefix("/view/", http.FileServer(http.Dir(cfg.HumanViewDir()))))
	mux.Handle("/media/", http.StripPrefix("/media/", http.FileServer(http.Dir(cfg.MediaDir()))))

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		convs, err := st.ListConversations()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = searchTmpl.Execute(w, struct {
			Title         string
			Conversations []model.Conversation
		}{
			Title:         cfg.Render.Title,
			Conversations: convs,
		})
	})

	mux.HandleFunc("/api/search", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		conv := r.URL.Query().Get("conv")
		msgType := r.URL.Query().Get("type")
		limit := 100
		if lStr := r.URL.Query().Get("limit"); lStr != "" {
			if n, err := strconv.Atoi(lStr); err == nil && n > 0 {
				limit = n
			}
		}

		msgs, err := st.SearchMessages(q, conv, msgType, limit)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		items := make([]searchAPIItem, 0, len(msgs))
		for _, m := range msgs {
			t := time.Unix(m.Timestamp, 0)
			month := t.Format("2006-01")
			mediaURL := ""
			if m.MediaRelPath != "" {
				mediaURL = "/media/" + filepath.ToSlash(m.MediaRelPath)
			}
			items = append(items, searchAPIItem{
				ConversationID: m.ConversationID,
				ServerID:       m.ServerID,
				Timestamp:      m.Timestamp,
				TimeFormatted:  t.Format("2006-01-02 15:04:05"),
				Month:          month,
				SenderName:     m.SenderName,
				Type:           m.Type,
				Content:        m.Content,
				SourceDevice:   m.SourceDevice,
				MediaURL:       mediaURL,
				MediaOrigName:  m.MediaOrigName,
				ASRText:        m.ASRText,
				OCRText:        m.OCRText,
				DocText:        m.DocText,
				VideoASRText:   m.VideoASRText,
				MonthViewURL:   fmt.Sprintf("/view/%s/%s.html", SafeSlug(m.ConversationID), month),
			})
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total":   len(items),
			"results": items,
		})
	})

	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		summary, err := st.GetStatusSummary()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(summary)
	})

	return mux, nil
}
