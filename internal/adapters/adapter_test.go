package adapters

import (
	"context"
	"net/http"
	"net/http/httptest"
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
