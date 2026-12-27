package adapters

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Markkkkkkkk/WeChatAnalysis/internal/model"
)

type chatLabHeader struct {
	Version    string `json:"version"`
	ExportedAt int64  `json:"exported_at"`
	Generator  string `json:"generator"`
}

type chatLabMeta struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Platform string `json:"platform"`
	Kind     string `json:"kind"`
	GroupID  string `json:"group_id"`
}

type chatLabMember struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	IsSelf bool   `json:"is_self"`
}

type chatLabMessage struct {
	ID             int64  `json:"id"`
	ServerID       string `json:"server_id"`
	Seq            int64  `json:"seq"`
	Timestamp      int64  `json:"timestamp"`
	Sender         string `json:"sender"`
	SenderName     string `json:"sender_name"`
	Type           string `json:"type"`
	Content        string `json:"content"`
	MediaPath      string `json:"media_path"`
	FilePath       string `json:"file_path"`
	FileName       string `json:"file_name"`
	Duration       int    `json:"duration"`
	ReplyTo        string `json:"reply_to"`
	ConversationID string `json:"conversation_id"`
}

type chatLabDoc struct {
	ChatLab  *chatLabHeader   `json:"chatlab"`
	Meta     *chatLabMeta     `json:"meta"`
	Members  []chatLabMember  `json:"members"`
	Messages []chatLabMessage `json:"messages"`
}

type chatLabJSONLLine struct {
	RecordType string          `json:"_record"` // optional: meta | members | message
	ChatLab    *chatLabHeader  `json:"chatlab"`
	Meta       *chatLabMeta    `json:"meta"`
	Members    []chatLabMember `json:"members"`
	// Message fields directly on the line
	ID             int64  `json:"id"`
	ServerID       string `json:"server_id"`
	Seq            int64  `json:"seq"`
	Timestamp      int64  `json:"timestamp"`
	Sender         string `json:"sender"`
	SenderName     string `json:"sender_name"`
	Type           string `json:"type"`
	Content        string `json:"content"`
	MediaPath      string `json:"media_path"`
	FilePath       string `json:"file_path"`
	FileName       string `json:"file_name"`
	Duration       int    `json:"duration"`
	ReplyTo        string `json:"reply_to"`
	ConversationID string `json:"conversation_id"`
}

// ChatLabAdapter reads WeFlow's ChatLab JSON and streaming ChatLab-JSONL exports.
type ChatLabAdapter struct {
	FilePath     string
	IsJSONL      bool
	SourceDevice string
}

func (a *ChatLabAdapter) Name() string {
	if a.IsJSONL {
		return FormatChatLabJSONL
	}
	return FormatChatLab
}

func (a *ChatLabAdapter) Stream(
	ctx context.Context,
	onConv func(model.Conversation, []model.Member) error,
	onMsg func(ParsedMessage) error,
) error {
	if a.IsJSONL {
		return a.streamJSONL(ctx, onConv, onMsg)
	}
	return a.streamJSON(ctx, onConv, onMsg)
}

func (a *ChatLabAdapter) buildConv(meta *chatLabMeta, members []chatLabMember) (model.Conversation, []model.Member, map[string]string) {
	convID := ""
	convName := ""
	kind := "private"
	platform := "wechat"
	if meta != nil {
		convID = firstNonEmpty(meta.ID, meta.GroupID, meta.Name)
		convName = firstNonEmpty(meta.Name, convID)
		if meta.Kind != "" {
			kind = meta.Kind
		}
		if meta.Platform != "" {
			platform = meta.Platform
		}
	}
	if convID == "" {
		base := strings.TrimSuffix(filepath.Base(a.FilePath), filepath.Ext(a.FilePath))
		convID = base
		convName = base
	}
	conv := model.Conversation{
		ID:       convID,
		Name:     convName,
		Kind:     kind,
		Platform: platform,
	}
	memberMap := make(map[string]string, len(members))
	outMembers := make([]model.Member, 0, len(members))
	for _, m := range members {
		memberMap[m.ID] = m.Name
		outMembers = append(outMembers, model.Member{
			ConversationID: convID,
			ID:             m.ID,
			Name:           m.Name,
			IsSelf:         m.IsSelf,
		})
	}
	return conv, outMembers, memberMap
}

func (a *ChatLabAdapter) convertMsg(convID string, memberMap map[string]string, baseDir string, raw []byte, m chatLabMessage) ParsedMessage {
	cid := firstNonEmpty(m.ConversationID, convID)
	msgType := NormalizeMsgType(m.Type)
	mediaRaw := firstNonEmpty(m.MediaPath, m.FilePath)
	mediaLocal := resolveMediaPath(baseDir, mediaRaw)
	origName := firstNonEmpty(m.FileName, filepath.Base(mediaRaw))
	if mediaRaw == "" {
		origName = ""
	}
	senderName := firstNonEmpty(m.SenderName, memberMap[m.Sender], m.Sender)
	serverID := strings.TrimSpace(m.ServerID)
	if serverID == "" {
		serverID = FallbackServerID(cid, m.Timestamp, m.Sender, msgType, m.Content, mediaRaw)
	}
	seq := m.Seq
	if seq == 0 {
		seq = m.ID
	}
	return ParsedMessage{
		Message: model.Message{
			ConversationID:   cid,
			ServerID:         serverID,
			Seq:              seq,
			Timestamp:        m.Timestamp,
			SenderID:         m.Sender,
			SenderName:       senderName,
			Type:             msgType,
			Content:          m.Content,
			MediaDurationSec: m.Duration,
			ReplyToID:        m.ReplyTo,
			SourceDevice:     a.SourceDevice,
			RawJSON:          string(raw),
		},
		LocalMediaPath: mediaLocal,
		OrigMediaName:  origName,
	}
}

func (a *ChatLabAdapter) streamJSON(
	ctx context.Context,
	onConv func(model.Conversation, []model.Member) error,
	onMsg func(ParsedMessage) error,
) error {
	raw, err := os.ReadFile(a.FilePath)
	if err != nil {
		return err
	}
	var doc chatLabDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("parse chatlab json %s: %w", a.FilePath, err)
	}
	conv, members, memberMap := a.buildConv(doc.Meta, doc.Members)
	if err := onConv(conv, members); err != nil {
		return err
	}
	baseDir := filepath.Dir(a.FilePath)
	for _, m := range doc.Messages {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		rawMsg, _ := json.Marshal(m)
		if err := onMsg(a.convertMsg(conv.ID, memberMap, baseDir, rawMsg, m)); err != nil {
			return err
		}
	}
	return nil
}

func (a *ChatLabAdapter) streamJSONL(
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
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)

	var convID string
	memberMap := make(map[string]string)
	convEmitted := false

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
		var rec chatLabJSONLLine
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return fmt.Errorf("parse chatlab-jsonl %s:%d: %w", a.FilePath, lineNo, err)
		}

		// Header / metadata line
		if rec.Meta != nil || len(rec.Members) > 0 || rec.ChatLab != nil {
			conv, members, mmap := a.buildConv(rec.Meta, rec.Members)
			if conv.ID != "" {
				convID = conv.ID
			}
			for k, v := range mmap {
				memberMap[k] = v
			}
			if err := onConv(conv, members); err != nil {
				return err
			}
			convEmitted = true
			// If this line was purely header, continue
			if rec.Timestamp == 0 && rec.Sender == "" && rec.Content == "" {
				continue
			}
		}

		if !convEmitted {
			conv, members, _ := a.buildConv(nil, nil)
			convID = conv.ID
			if err := onConv(conv, members); err != nil {
				return err
			}
			convEmitted = true
		}

		msg := chatLabMessage{
			ID:             rec.ID,
			ServerID:       rec.ServerID,
			Seq:            rec.Seq,
			Timestamp:      rec.Timestamp,
			Sender:         rec.Sender,
			SenderName:     rec.SenderName,
			Type:           rec.Type,
			Content:        rec.Content,
			MediaPath:      rec.MediaPath,
			FilePath:       rec.FilePath,
			FileName:       rec.FileName,
			Duration:       rec.Duration,
			ReplyTo:        rec.ReplyTo,
			ConversationID: rec.ConversationID,
		}
		if err := onMsg(a.convertMsg(convID, memberMap, baseDir, []byte(line), msg)); err != nil {
			return err
		}
	}
	return sc.Err()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
