package adapters

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Markkkkkkkk/WeChatAnalysis/internal/model"
)

const (
	FormatAuto         = "auto"
	FormatChatLab      = "chatlab"
	FormatChatLabJSONL = "chatlab-jsonl"
	FormatChatlog      = "chatlog"
	FormatMoect        = "moect"
)

// ParsedMessage wraps a normalized message with optional local media file path to ingest.
type ParsedMessage struct {
	Message        model.Message
	LocalMediaPath string
	OrigMediaName  string
}

// Adapter streams conversations, members, and messages from an external export source.
type Adapter interface {
	Name() string
	Stream(
		ctx context.Context,
		onConv func(model.Conversation, []model.Member) error,
		onMsg func(ParsedMessage) error,
	) error
}

// FallbackServerID generates a deterministic ID when an export lacks a native server_id.
func FallbackServerID(convID string, ts int64, senderID, msgType, content, mediaHint string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%d|%s|%s|%s|%s", convID, ts, senderID, msgType, strings.TrimSpace(content), mediaHint)
	return "fp_" + hex.EncodeToString(h.Sum(nil))[:24]
}

// NormalizeMsgType maps string or numeric WeChat message types into canonical constants.
func NormalizeMsgType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "text", "txt":
		return model.MsgText
	case "3", "image", "img", "photo":
		return model.MsgImage
	case "34", "voice", "audio":
		return model.MsgVoice
	case "43", "62", "video":
		return model.MsgVideo
	case "47", "sticker", "emoji", "emoticon":
		return model.MsgSticker
	case "49", "file", "document", "doc":
		return model.MsgFile
	case "quote", "reply", "refer":
		return model.MsgQuote
	case "10000", "10002", "system", "sys", "revoke":
		return model.MsgSystem
	default:
		return model.MsgOther
	}
}

// DetectFileFormat inspects the beginning of a file to pick the right adapter format.
func DetectFileFormat(filePath string) (string, error) {
	ext := strings.ToLower(filepath.Ext(filePath))
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var firstLine string
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" {
			firstLine = line
			break
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	if firstLine == "" {
		return "", fmt.Errorf("empty input file: %s", filePath)
	}

	if strings.HasPrefix(firstLine, "{") && strings.HasSuffix(firstLine, "}") {
		var probe map[string]any
		if json.Unmarshal([]byte(firstLine), &probe) == nil {
			if metaRaw, ok := probe["metadata"].(map[string]any); ok {
				if app, _ := metaRaw["application"].(string); strings.EqualFold(app, "Moect") {
					return FormatMoect, nil
				}
			}
			if _, ok := probe["sender_wxid"]; ok {
				if _, ok2 := probe["create_time"]; ok2 {
					return FormatMoect, nil
				}
			}
			if ext == ".jsonl" {
				return FormatChatLabJSONL, nil
			}
			if _, ok := probe["chatlab"]; ok {
				if sc.Scan() && strings.TrimSpace(sc.Text()) != "" {
					return FormatChatLabJSONL, nil
				}
				return FormatChatLab, nil
			}
			if _, ok := probe["talker"]; ok {
				if sc.Scan() && strings.TrimSpace(sc.Text()) != "" {
					return FormatChatlog, nil
				}
				return FormatChatlog, nil
			}
		}
	}

	if ext == ".jsonl" {
		return FormatChatLabJSONL, nil
	}

	if strings.HasPrefix(firstLine, "[") {
		return FormatChatlog, nil
	}

	// Fallback: peek full JSON keys
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return "", err
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err == nil {
		if _, ok := root["chatlab"]; ok {
			return FormatChatLab, nil
		}
		if _, ok := root["messages"]; ok {
			if _, ok := root["meta"]; ok {
				return FormatChatLab, nil
			}
		}
		if _, ok := root["talker"]; ok {
			return FormatChatlog, nil
		}
	}
	return FormatChatLab, nil
}

func resolveMediaPath(baseDir, rawPath string) string {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return ""
	}
	cleaned := filepath.FromSlash(rawPath)
	if filepath.IsAbs(cleaned) {
		return cleaned
	}
	return filepath.Join(baseDir, cleaned)
}
