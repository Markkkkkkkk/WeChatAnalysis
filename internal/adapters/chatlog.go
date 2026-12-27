package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Markkkkkkkk/WeChatAnalysis/internal/model"
)

type chatlogMessage struct {
	ServerID   string         `json:"server_id"`
	Seq        int64          `json:"seq"`
	Time       string         `json:"time"`
	Timestamp  int64          `json:"timestamp"`
	Talker     string         `json:"talker"`
	TalkerName string         `json:"talkerName"`
	Sender     string         `json:"sender"`
	SenderName string         `json:"senderName"`
	IsSelf     bool           `json:"isSelf"`
	Type       any            `json:"type"` // int or string
	Content    string         `json:"content"`
	MediaPath  string         `json:"media_path"`
	Duration   int            `json:"duration"`
	ReplyTo    string         `json:"reply_to"`
	Contents   map[string]any `json:"contents"`
}

type chatlogEnvelope struct {
	Talker     string           `json:"talker"`
	TalkerName string           `json:"talkerName"`
	Kind       string           `json:"kind"`
	Messages   []chatlogMessage `json:"messages"`
}

// ChatlogAdapter reads sjzar/chatlog JSON files or HTTP API responses.
type ChatlogAdapter struct {
	FilePath     string
	BaseDir      string
	RawData      []byte
	SourceDevice string
	DefaultTalker string
}

func (a *ChatlogAdapter) Name() string {
	return FormatChatlog
}

func (a *ChatlogAdapter) Stream(
	ctx context.Context,
	onConv func(model.Conversation, []model.Member) error,
	onMsg func(ParsedMessage) error,
) error {
	raw := a.RawData
	baseDir := a.BaseDir
	if len(raw) == 0 {
		var err error
		raw, err = os.ReadFile(a.FilePath)
		if err != nil {
			return err
		}
		baseDir = filepath.Dir(a.FilePath)
	}

	trimmed := strings.TrimSpace(string(raw))
	var msgs []chatlogMessage
	var env chatlogEnvelope

	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal(raw, &msgs); err != nil {
			return fmt.Errorf("parse chatlog json array: %w", err)
		}
	} else {
		if err := json.Unmarshal(raw, &env); err != nil {
			return fmt.Errorf("parse chatlog json object: %w", err)
		}
		msgs = env.Messages
	}

	seenConvs := make(map[string]bool)
	seenMembers := make(map[string]model.Member)

	for _, m := range msgs {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		convID := firstNonEmpty(m.Talker, env.Talker, a.DefaultTalker)
		if convID == "" {
			convID = strings.TrimSuffix(filepath.Base(a.FilePath), filepath.Ext(a.FilePath))
		}
		convName := firstNonEmpty(m.TalkerName, env.TalkerName, convID)
		kind := env.Kind
		if kind == "" {
			if strings.HasSuffix(convID, "@chatroom") || strings.Contains(convID, "group") {
				kind = "group"
			} else {
				kind = "private"
			}
		}

		if !seenConvs[convID] {
			seenConvs[convID] = true
			if err := onConv(model.Conversation{
				ID:       convID,
				Name:     convName,
				Kind:     kind,
				Platform: "wechat",
			}, nil); err != nil {
				return err
			}
		}

		if m.Sender != "" {
			key := convID + "|" + m.Sender
			if _, ok := seenMembers[key]; !ok {
				mb := model.Member{
					ConversationID: convID,
					ID:             m.Sender,
					Name:           firstNonEmpty(m.SenderName, m.Sender),
					IsSelf:         m.IsSelf,
				}
				seenMembers[key] = mb
				if err := onConv(model.Conversation{ID: convID, Name: convName, Kind: kind, Platform: "wechat"}, []model.Member{mb}); err != nil {
					return err
				}
			}
		}

		ts := parseChatlogTime(m.Timestamp, m.Time)
		msgType := NormalizeMsgType(stringifyAny(m.Type))
		mediaRaw, origName, dur := extractChatlogMedia(m)
		localMedia := resolveMediaPath(baseDir, mediaRaw)
		if origName == "" && mediaRaw != "" {
			origName = filepath.Base(mediaRaw)
		}

		serverID := strings.TrimSpace(m.ServerID)
		if serverID == "" {
			serverID = FallbackServerID(convID, ts, m.Sender, msgType, m.Content, mediaRaw)
		}

		rawBytes, _ := json.Marshal(m)
		pm := ParsedMessage{
			Message: model.Message{
				ConversationID:   convID,
				ServerID:         serverID,
				Seq:              m.Seq,
				Timestamp:        ts,
				SenderID:         m.Sender,
				SenderName:       firstNonEmpty(m.SenderName, m.Sender),
				Type:             msgType,
				Content:          m.Content,
				MediaDurationSec: dur,
				ReplyToID:        m.ReplyTo,
				SourceDevice:     a.SourceDevice,
				RawJSON:          string(rawBytes),
			},
			LocalMediaPath: localMedia,
			OrigMediaName:  origName,
		}
		if err := onMsg(pm); err != nil {
			return err
		}
	}
	return nil
}

// FetchFromChatlogAPI pulls JSON messages from a running sjzar/chatlog HTTP server.
func FetchFromChatlogAPI(ctx context.Context, baseURL, talker string, sinceTS int64, timeoutSec int) (*ChatlogAdapter, error) {
	if timeoutSec <= 0 {
		timeoutSec = 30
	}
	u, err := url.Parse(strings.TrimRight(baseURL, "/") + "/api/v1/chatlog")
	if err != nil {
		return nil, fmt.Errorf("invalid chatlog url: %w", err)
	}
	q := u.Query()
	q.Set("talker", talker)
	q.Set("format", "json")
	if sinceTS > 0 {
		startDay := time.Unix(sinceTS, 0).Format("2006-01-02")
		endDay := time.Now().Format("2006-01-02")
		q.Set("time", startDay+"~"+endDay)
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: time.Duration(timeoutSec) * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request chatlog api %s: %w", u.String(), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("chatlog api HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read chatlog api body: %w", err)
	}
	return &ChatlogAdapter{
		RawData:       body,
		DefaultTalker: talker,
		SourceDevice:  "chatlog_api",
	}, nil
}

func parseChatlogTime(ts int64, iso string) int64 {
	if ts > 0 {
		if ts > 1e12 {
			return ts / 1000
		}
		return ts
	}
	iso = strings.TrimSpace(iso)
	if iso == "" {
		return 0
	}
	layouts := []string{
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.ParseInLocation(layout, iso, time.Local); err == nil {
			return t.Unix()
		}
	}
	return 0
}

func stringifyAny(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		return ""
	}
}

func extractChatlogMedia(m chatlogMessage) (mediaPath, origName string, dur int) {
	mediaPath = strings.TrimSpace(m.MediaPath)
	dur = m.Duration
	if m.Contents != nil {
		if mediaPath == "" {
			for _, k := range []string{"path", "file", "imgfile", "voicefile", "videofile"} {
				if s, ok := m.Contents[k].(string); ok && strings.TrimSpace(s) != "" {
					mediaPath = strings.TrimSpace(s)
					break
				}
			}
		}
		if s, ok := m.Contents["title"].(string); ok && strings.TrimSpace(s) != "" {
			origName = strings.TrimSpace(s)
		}
		if dur == 0 {
			if f, ok := m.Contents["duration"].(float64); ok {
				dur = int(f)
			}
		}
	}
	return mediaPath, origName, dur
}
