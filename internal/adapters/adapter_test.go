package adapters

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Markkkkkkkk/WeChatAnalysis/internal/model"
)

func TestFetchFromChatlogAPI(t *testing.T) {
	var gotTalker, gotFormat, gotTime string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTalker = r.URL.Query().Get("talker")
		gotFormat = r.URL.Query().Get("format")
		gotTime = r.URL.Query().Get("time")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"server_id":"s1","seq":1,"time":"2026-12-20T10:00:00+08:00","talker":"wxid_alice","talkerName":"Alice","sender":"wxid_alice","senderName":"Alice","type":1,"content":"你好"},
			{"server_id":"s2","seq":2,"time":"2026-12-20T10:01:00+08:00","talker":"wxid_alice","talkerName":"Alice","sender":"wxid_me","senderName":"我","isSelf":true,"type":1,"content":"收到"}
		]`))
	}))
	defer srv.Close()

	ad, err := FetchFromChatlogAPI(context.Background(), srv.URL, "wxid_alice", 1797724800, 10)
	if err != nil {
		t.Fatalf("FetchFromChatlogAPI: %v", err)
	}
	if gotTalker != "wxid_alice" || gotFormat != "json" || !strings.Contains(gotTime, "~") {
		t.Fatalf("unexpected query params: talker=%q format=%q time=%q", gotTalker, gotFormat, gotTime)
	}

	var msgs []ParsedMessage
	err = ad.Stream(context.Background(),
		func(c model.Conversation, m []model.Member) error { return nil },
		func(pm ParsedMessage) error {
			msgs = append(msgs, pm)
			return nil
		},
	)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Message.Content != "你好" || msgs[1].Message.ServerID != "s2" {
		t.Fatalf("unexpected parsed messages: %+v", msgs)
	}
}

func TestMoectAdapter(t *testing.T) {
	dir := t.TempDir()
	jsonlPath := filepath.Join(dir, "sample_moect.jsonl")
	content := strings.Join([]string{
		`{"metadata":{"application":"Moect","version":"2.1.1","session":"wxid_friend1","name":"测试好友","exported_at":"2026-12-27T10:00:00","time_zone":"Asia/Shanghai"}}`,
		`{"local_id":1,"server_id":"1001","type":1,"create_time":1700000000,"sender_wxid":"wxid_me","is_sender":true,"session":"wxid_friend1","text":"你好世界","kind":"text","time_str":"2023-11-15 06:13:20","sender":"我","resources":[]}`,
		`{"local_id":2,"server_id":"1002","type":34,"create_time":1700000060,"sender_wxid":"wxid_friend1","is_sender":false,"session":"wxid_friend1","text":"[语音]","extra":{"voice_length":"5"},"kind":"voice","time_str":"2023-11-15 06:14:20","sender":"测试好友","resources":[{"kind":"audio","path":"sample_assets/resources/audio/v1.wav","name":"playback.wav","status":"available","role":"main"}]}`,
		`{"local_id":3,"server_id":"1003","type":3,"create_time":1700000120,"sender_wxid":"wxid_friend1","is_sender":false,"session":"wxid_friend1","text":"[图片]","extra":{},"kind":"image","time_str":"2023-11-15 06:15:20","sender":"测试好友","resources":[{"kind":"original","path":"sample_assets/resources/original/i1.wxgf","name":"orig.wxgf","status":"available","role":"original"},{"kind":"image","path":"sample_assets/resources/image/i1.png","name":"pic.png","status":"available","role":"main"}]}`,
	}, "\n")
	if err := os.WriteFile(jsonlPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	fmtName, err := DetectFileFormat(jsonlPath)
	if err != nil {
		t.Fatalf("DetectFileFormat: %v", err)
	}
	if fmtName != FormatMoect {
		t.Fatalf("expected format %q, got %q", FormatMoect, fmtName)
	}

	ad := &MoectAdapter{FilePath: jsonlPath, SourceDevice: "home_pc"}
	var conv model.Conversation
	var members []model.Member
	var msgs []ParsedMessage
	err = ad.Stream(context.Background(),
		func(c model.Conversation, m []model.Member) error {
			conv = c
			members = append(members, m...)
			return nil
		},
		func(pm ParsedMessage) error {
			msgs = append(msgs, pm)
			return nil
		},
	)
	if err != nil {
		t.Fatalf("stream moect: %v", err)
	}
	if conv.ID != "wxid_friend1" || conv.Name != "测试好友" {
		t.Fatalf("unexpected conv: %+v", conv)
	}
	if len(members) != 2 {
		t.Fatalf("expected 2 members, got %d", len(members))
	}
	if len(msgs) != 3 {
		t.Fatalf("expected 3 messages, got %d", len(msgs))
	}
	if msgs[1].Message.Type != model.MsgVoice || msgs[1].Message.MediaDurationSec != 5 {
		t.Fatalf("unexpected voice msg: %+v", msgs[1].Message)
	}
	if !strings.HasSuffix(filepath.ToSlash(msgs[1].LocalMediaPath), "sample_assets/resources/audio/v1.wav") {
		t.Fatalf("unexpected voice media path: %s", msgs[1].LocalMediaPath)
	}
	if !strings.HasSuffix(filepath.ToSlash(msgs[2].LocalMediaPath), "sample_assets/resources/image/i1.png") {
		t.Fatalf("expected role=main image over original, got: %s", msgs[2].LocalMediaPath)
	}
}
