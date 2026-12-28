package model

const (
	MsgText    = "text"
	MsgImage   = "image"
	MsgVoice   = "voice"
	MsgVideo   = "video"
	MsgFile    = "file"
	MsgSticker = "sticker"
	MsgQuote   = "quote"
	MsgSystem  = "system"
	MsgOther   = "other"
)

const (
	TaskASR         = "asr"
	TaskOCR         = "ocr"
	TaskVision      = "vision"
	TaskDoc         = "doc"
	TaskVideoASR    = "video_asr"
	TaskVideoVision = "video_vision"
)

const (
	StatusPending = "pending"
	StatusRunning = "running"
	StatusDone    = "done"
	StatusFailed  = "failed"
)

type Conversation struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Kind         string `json:"kind"` // private | group
	Platform     string `json:"platform"`
	LastMsgTS    int64  `json:"last_msg_ts"`
	MessageCount int64  `json:"message_count"`
}

type Member struct {
	ConversationID string `json:"conversation_id"`
	ID             string `json:"id"`
	Name           string `json:"name"`
	IsSelf         bool   `json:"is_self"`
}

type Message struct {
	ConversationID   string `json:"conversation_id"`
	ServerID         string `json:"server_id"`
	Seq              int64  `json:"seq"`
	Timestamp        int64  `json:"timestamp"`
	SenderID         string `json:"sender_id"`
	SenderName       string `json:"sender_name"`
	Type             string `json:"type"`
	Content          string `json:"content"`
	MediaSHA256      string `json:"media_sha256,omitempty"`
	MediaRelPath     string `json:"media_rel_path,omitempty"`
	MediaOrigName    string `json:"media_orig_name,omitempty"`
	MediaSizeBytes   int64  `json:"media_size_bytes,omitempty"`
	MediaDurationSec int    `json:"media_duration_sec,omitempty"`
	ReplyToID        string `json:"reply_to_id,omitempty"`
	SourceDevice     string `json:"source_device"`
	RawJSON          string `json:"raw_json,omitempty"`
}

type EnrichedMessage struct {
	Message
	IsSelf          bool   `json:"is_self"`
	ASRText         string `json:"asr_text,omitempty"`
	OCRText         string `json:"ocr_text,omitempty"`
	VisionText      string `json:"vision_text,omitempty"`
	DocText         string `json:"doc_text,omitempty"`
	VideoASRText    string `json:"video_asr_text,omitempty"`
	VideoVisionText string `json:"video_vision_text,omitempty"`
}

type MediaAsset struct {
	SHA256      string `json:"sha256"`
	Kind        string `json:"kind"`
	Ext         string `json:"ext"`
	RelPath     string `json:"rel_path"`
	SizeBytes   int64  `json:"size_bytes"`
	OrigName    string `json:"orig_name"`
	DurationSec int    `json:"duration_sec"`
	CreatedAt   int64  `json:"created_at"`
}

type MediaTask struct {
	MediaSHA256 string `json:"media_sha256"`
	TaskType    string `json:"task_type"`
	Provider    string `json:"provider"`
	Status      string `json:"status"`
	ResultText  string `json:"result_text"`
	ResultJSON  string `json:"result_json"`
	ErrorMsg    string `json:"error_msg"`
	Attempts    int    `json:"attempts"`
	UpdatedAt   int64  `json:"updated_at"`
	// Joined convenience fields from media_assets
	MediaRelPath  string `json:"media_rel_path,omitempty"`
	MediaOrigName string `json:"media_orig_name,omitempty"`
	MediaKind     string `json:"media_kind,omitempty"`
	MediaExt      string `json:"media_ext,omitempty"`
	MediaSize     int64  `json:"media_size,omitempty"`
}

type SyncRun struct {
	ID            int64  `json:"id"`
	SourceDevice  string `json:"source_device"`
	Adapter       string `json:"adapter"`
	InputPath     string `json:"input_path"`
	Inserted      int64  `json:"inserted"`
	Updated       int64  `json:"updated"`
	Skipped       int64  `json:"skipped"`
	MediaAdded    int64  `json:"media_added"`
	MediaDeduped  int64  `json:"media_deduped"`
	StartedAt     int64  `json:"started_at"`
	FinishedAt    int64  `json:"finished_at"`
}

type StatusSummary struct {
	Conversations  []Conversation   `json:"conversations"`
	TotalMessages  int64            `json:"total_messages"`
	TotalMedia     int64            `json:"total_media"`
	TotalMediaSize int64            `json:"total_media_size"`
	TaskCounts     map[string]int64 `json:"task_counts"`
	RecentRuns     []SyncRun        `json:"recent_runs"`
}
