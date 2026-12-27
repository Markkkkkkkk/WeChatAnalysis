package adapters

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Markkkkkkkk/WeChatAnalysis/internal/model"
)

type moectMetadata struct {
	Application string `json:"application"`
	Version     string `json:"version"`
	Session     string `json:"session"`
	Name        string `json:"name"`
	ExportedAt  string `json:"exported_at"`
	TimeZone    string `json:"time_zone"`
}

type moectResource struct {
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	Role    string `json:"role"`
	Quality string `json:"quality"`
	Size    int64  `json:"size"`
}

type moectJSONLLine struct {
	Metadata   *moectMetadata  `json:"metadata"`
	LocalID    int64           `json:"local_id"`
	ServerID   string          `json:"server_id"`
	Type       any             `json:"type"`
	TypeName   string          `json:"type_name"`
	CreateTime int64           `json:"create_time"`
	TimeStr    string          `json:"time_str"`
	SenderWxid string          `json:"sender_wxid"`
	Sender     string          `json:"sender"`
	IsSender   bool            `json:"is_sender"`
	Session    string          `json:"session"`
	Text       string          `json:"text"`
	Kind       string          `json:"kind"`
	Extra      map[string]any  `json:"extra"`
	Resources  []moectResource `json:"resources"`
}

// MoectAdapter reads Moect JSONL exports (line 0 metadata + message lines with resources).
type MoectAdapter struct {
	FilePath     string
	SourceDevice string
}

func (a *MoectAdapter) Name() string {
	return FormatMoect
}

func (a *MoectAdapter) Stream(
	ctx context.Context,
	onConv func(model.Conversation, []model.Member) error,
	onMsg func(ParsedMessage) error,
) error {
	f, err := os.Open(a.FilePath)
	if err != nil {
		return err
	}
	defer f.Close()

	baseDir := filepath.Dir(a.FilePath)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 128*1024), 16*1024*1024)

	var conv model.Conversation
	convEmitted := false
	seenMembers := make(map[string]bool)

	lineNo := 0
	for sc.Scan() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}

		var rec moectJSONLLine
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return fmt.Errorf("parse moect jsonl %s:%d: %w", a.FilePath, lineNo, err)
		}

		if rec.Metadata != nil {
			convID := strings.TrimSpace(rec.Metadata.Session)
			if convID == "" {
				convID = strings.TrimSuffix(filepath.Base(a.FilePath), filepath.Ext(a.FilePath))
			}
			convName := firstNonEmpty(rec.Metadata.Name, convID)
			kind := "private"
			if strings.HasSuffix(convID, "@chatroom") {
				kind = "group"
			}
			conv = model.Conversation{
				ID:       convID,
				Name:     convName,
				Kind:     kind,
				Platform: "wechat",
			}
			if err := onConv(conv, nil); err != nil {
				return err
			}
			convEmitted = true
			continue
		}

		convID := firstNonEmpty(rec.Session, conv.ID)
		if convID == "" {
			convID = strings.TrimSuffix(filepath.Base(a.FilePath), filepath.Ext(a.FilePath))
		}
		if !convEmitted {
			kind := "private"
			if strings.HasSuffix(convID, "@chatroom") {
				kind = "group"
			}
			conv = model.Conversation{
				ID:       convID,
				Name:     convID,
				Kind:     kind,
				Platform: "wechat",
			}
			if err := onConv(conv, nil); err != nil {
				return err
			}
			convEmitted = true
		}

		senderID := firstNonEmpty(rec.SenderWxid, rec.Sender)
		senderName := firstNonEmpty(rec.Sender, rec.SenderWxid)
		if senderID != "" {
			mKey := convID + "|" + senderID
			if !seenMembers[mKey] {
				seenMembers[mKey] = true
				mb := model.Member{
					ConversationID: convID,
					ID:             senderID,
					Name:           senderName,
					IsSelf:         rec.IsSender,
				}
				if err := onConv(conv, []model.Member{mb}); err != nil {
					return err
				}
			}
		}

		ts := parseChatlogTime(rec.CreateTime, rec.TimeStr)
		msgType := NormalizeMsgType(firstNonEmpty(rec.Kind, stringifyAny(rec.Type)))

		mediaRaw, origName := pickMoectResource(rec.Resources, rec.Extra)
		localMedia := resolveMediaPath(baseDir, mediaRaw)
		if origName == "" && mediaRaw != "" {
			origName = filepath.Base(mediaRaw)
		}

		dur := extractMoectDuration(rec.Extra)
		replyTo := extractMoectReplyTo(rec.Extra)

		serverID := strings.TrimSpace(rec.ServerID)
		if serverID == "" {
			serverID = FallbackServerID(convID, ts, senderID, msgType, rec.Text, mediaRaw)
		}

		pm := ParsedMessage{
			Message: model.Message{
				ConversationID:   convID,
				ServerID:         serverID,
				Seq:              rec.LocalID,
				Timestamp:        ts,
				SenderID:         senderID,
				SenderName:       senderName,
				Type:             msgType,
				Content:          rec.Text,
				MediaDurationSec: dur,
				ReplyToID:        replyTo,
				SourceDevice:     a.SourceDevice,
				RawJSON:          line,
			},
			LocalMediaPath: localMedia,
			OrigMediaName:  origName,
		}
		if err := onMsg(pm); err != nil {
			return err
		}
	}
	return sc.Err()
}

func pickMoectResource(resources []moectResource, extra map[string]any) (relPath, origName string) {
	var best *moectResource
	for i := range resources {
		r := &resources[i]
		if strings.TrimSpace(r.Path) == "" {
			continue
		}
		if r.Status != "" && !strings.EqualFold(r.Status, "available") {
			continue
		}
		if strings.EqualFold(r.Role, "main") {
			best = r
			break
		}
		if best == nil {
			best = r
		}
	}
	if best != nil {
		relPath = strings.TrimSpace(best.Path)
		origName = strings.TrimSpace(best.Name)
	}
	if extra != nil {
		for _, k := range []string{"filename", "title"} {
			if s, ok := extra[k].(string); ok && strings.TrimSpace(s) != "" {
				origName = strings.TrimSpace(s)
				break
			}
		}
	}
	return relPath, origName
}

func extractMoectDuration(extra map[string]any) int {
	if extra == nil {
		return 0
	}
	for _, k := range []string{"voice_length", "duration", "duration_sec"} {
		v, ok := extra[k]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case float64:
			if x > 1000 {
				return int(x / 1000)
			}
			return int(x)
		case string:
			s := strings.TrimSpace(strings.TrimSuffix(x, "s"))
			if s == "" {
				continue
			}
			if n, err := strconv.Atoi(s); err == nil {
				if n > 1000 {
					return n / 1000
				}
				return n
			}
		}
	}
	return 0
}

func extractMoectReplyTo(extra map[string]any) string {
	if extra == nil {
		return ""
	}
	for _, k := range []string{"reply_to", "refer_server_id", "refer_id"} {
		if s, ok := extra[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	if ref, ok := extra["refer"].(map[string]any); ok {
		for _, k := range []string{"server_id", "id", "title"} {
			if s, ok := ref[k].(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}
