package pipeline_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Markkkkkkkk/WeChatAnalysis/internal/adapters"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/aiexport"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/config"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/demo"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/enrich"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/media"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/model"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/store"
	"github.com/Markkkkkkkk/WeChatAnalysis/internal/viewer"
)

func TestFullPipelineMergeResumeAndIncremental(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	cfg := config.DefaultConfig()
	cfg.DataDir = filepath.Join(tmpDir, "data")
	cfg.Enrich.ASR.Provider = "mock"
	cfg.Enrich.OCR.Provider = "mock"

	st, err := store.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	ms, err := media.NewStore(cfg.MediaDir())
	if err != nil {
		t.Fatalf("open media store: %v", err)
	}

	// 1. Generate two-device demo dataset
	gen, err := demo.Generate(cfg.ImportsDir())
	if err != nil {
		t.Fatalf("demo generate: %v", err)
	}

	// 2. Import Phone (ChatLab JSONL)
	resPhone, err := adapters.IngestPath(ctx, cfg, st, ms, gen.PhoneDir, "auto", "phone")
	if err != nil {
		t.Fatalf("import phone: %v", err)
	}
	if resPhone.Inserted != 8 {
		t.Fatalf("expected 8 phone messages inserted, got %d", resPhone.Inserted)
	}

	// 3. Import Company PC (Chatlog JSON) -> overlaps 2 messages + adds 2 unique + 1 shared PNG
	resPC, err := adapters.IngestPath(ctx, cfg, st, ms, gen.CompanyPCDir, "auto", "company_pc")
	if err != nil {
		t.Fatalf("import company_pc: %v", err)
	}
	if resPC.Inserted != 2 {
		t.Fatalf("expected 2 unique company_pc messages inserted, got %d", resPC.Inserted)
	}
	if resPC.Skipped+resPC.Updated != 2 {
		t.Fatalf("expected 2 overlapping messages deduped/merged, got skipped=%d updated=%d", resPC.Skipped, resPC.Updated)
	}
	if resPC.MediaDeduped < 1 {
		t.Fatalf("expected shared PNG to be deduplicated by SHA-256, got media_deduped=%d", resPC.MediaDeduped)
	}

	status, err := st.GetStatusSummary()
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if status.TotalMessages != 10 {
		t.Fatalf("expected 10 total unique merged messages, got %d", status.TotalMessages)
	}
	// Phone has 5 unique media (2 wav, 2 png, 1 txt) + PC has 2 unique new media (1 wav, 1 csv) + 1 deduped png = 7 unique media
	if status.TotalMedia != 7 {
		t.Fatalf("expected 7 unique media assets after SHA-256 dedup, got %d", status.TotalMedia)
	}

	// 4. Test crash/interruption & resume checkpointing
	provs, err := enrich.BuildProviders(cfg, "mock", "mock")
	if err != nil {
		t.Fatalf("build providers: %v", err)
	}

	// Run first 2 tasks only
	sum1, err := enrich.Run(ctx, st, ms, provs, enrich.RunOptions{Limit: 2})
	if err != nil {
		t.Fatalf("enrich batch 1: %v", err)
	}
	if sum1.Succeeded != 2 {
		t.Fatalf("expected 2 succeeded in batch 1, got %d", sum1.Succeeded)
	}

	// Simulate a hard crash leaving 1 task stuck in 'running'
	crashErr := errors.New("simulated power loss")
	_, err = enrich.Run(ctx, st, ms, provs, enrich.RunOptions{
		BeforeProcessHook: func(task model.MediaTask) error {
			return crashErr
		},
	})
	if !errors.Is(err, crashErr) {
		t.Fatalf("expected simulated crash error, got %v", err)
	}

	// Resume: must recover the 1 stale 'running' task and finish remaining 5 tasks (not redoing first 2)
	sumResume, err := enrich.Run(ctx, st, ms, provs, enrich.RunOptions{})
	if err != nil {
		t.Fatalf("enrich resume: %v", err)
	}
	if sumResume.RecoveredStale != 1 {
		t.Fatalf("expected 1 stale running task recovered, got %d", sumResume.RecoveredStale)
	}
	if sumResume.Succeeded != 5 {
		t.Fatalf("expected 5 remaining tasks completed on resume, got %d", sumResume.Succeeded)
	}

	// Re-running enrich now should do 0 work
	sumIdle, err := enrich.Run(ctx, st, ms, provs, enrich.RunOptions{})
	if err != nil {
		t.Fatalf("enrich idle: %v", err)
	}
	if sumIdle.TotalQueued != 0 {
		t.Fatalf("expected 0 pending tasks after completion, got %d", sumIdle.TotalQueued)
	}

	// 5. Incremental Render & AI Export
	r1, err := viewer.RenderAll(cfg, st, false)
	if err != nil {
		t.Fatalf("render 1: %v", err)
	}
	if r1.MonthsRendered != 3 || r1.MonthsSkipped != 0 {
		t.Fatalf("expected 3 months rendered (alice Nov+Dec, group Dec), got rendered=%d skipped=%d", r1.MonthsRendered, r1.MonthsSkipped)
	}

	// Verify HTML uses forward slashes for media URLs
	aliceDecHTML, err := os.ReadFile(filepath.Join(cfg.HumanViewDir(), "conv_alice", "2026-12.html"))
	if err != nil {
		t.Fatalf("read rendered html: %v", err)
	}
	htmlStr := string(aliceDecHTML)
	if strings.Contains(htmlStr, `src="..\..\archive`) {
		t.Fatalf("HTML contains Windows backslashes in media src!")
	}
	if !strings.Contains(htmlStr, `../../archive/media/voices/`) {
		t.Fatalf("HTML missing expected relative voice path")
	}
	if !strings.Contains(htmlStr, `[模拟转写:`) {
		t.Fatalf("HTML missing inline ASR transcript")
	}

	// Second render with no changes must skip all 3 months
	r2, err := viewer.RenderAll(cfg, st, false)
	if err != nil {
		t.Fatalf("render 2: %v", err)
	}
	if r2.MonthsRendered != 0 || r2.MonthsSkipped != 3 {
		t.Fatalf("expected 0 rendered / 3 skipped on unchanged render, got %d / %d", r2.MonthsRendered, r2.MonthsSkipped)
	}

	// Export AI bundle
	e1, err := aiexport.ExportAll(cfg, st, false)
	if err != nil {
		t.Fatalf("export-ai 1: %v", err)
	}
	if e1.MonthsExported != 3 {
		t.Fatalf("expected 3 AI months exported, got %d", e1.MonthsExported)
	}

	// Add 1 new message to conv_alice in 2026-12 -> ONLY 2026-12 should re-render & re-export!
	newMsg := []model.Message{{
		ConversationID: "conv_alice",
		ServerID:       "srv_alice_009",
		Seq:            9,
		Timestamp:      time.Date(2026, 12, 21, 9, 0, 0, 0, time.Local).Unix(),
		SenderID:       "wxid_me",
		SenderName:     "我",
		Type:           model.MsgText,
		Content:        "增量更新测试消息！",
		SourceDevice:   "home_pc",
	}}
	if _, _, _, err := st.UpsertMessagesBatch(ctx, newMsg); err != nil {
		t.Fatalf("upsert incremental msg: %v", err)
	}

	r3, err := viewer.RenderAll(cfg, st, false)
	if err != nil {
		t.Fatalf("render 3: %v", err)
	}
	if r3.MonthsRendered != 1 || r3.MonthsSkipped != 2 {
		t.Fatalf("expected incremental render (1 rendered, 2 skipped), got %d / %d", r3.MonthsRendered, r3.MonthsSkipped)
	}

	e2, err := aiexport.ExportAll(cfg, st, false)
	if err != nil {
		t.Fatalf("export-ai 2: %v", err)
	}
	if e2.MonthsExported != 1 || e2.MonthsSkipped != 2 {
		t.Fatalf("expected incremental AI export (1 exported, 2 skipped), got %d / %d", e2.MonthsExported, e2.MonthsSkipped)
	}

	// 6. Test FTS5 cross-month Chinese search (3+ rune trigram AND 2-rune LIKE fallback on both text & ASR)
	hitsLong, err := st.SearchMessages("方案细节", "", "", 20)
	if err != nil {
		t.Fatalf("fts 4-char search on ASR transcript: %v", err)
	}
	if len(hitsLong) < 2 {
		t.Fatalf("expected >=2 hits matching ASR transcript '方案细节', got %d", len(hitsLong))
	}
	hitsShort, err := st.SearchMessages("语音", "", "", 20)
	if err != nil {
		t.Fatalf("short 2-char CJK search: %v", err)
	}
	if len(hitsShort) < 1 {
		t.Fatalf("expected >=1 hit for 2-char query '语音', got %d", len(hitsShort))
	}

	// 7. Test embedded `serve` HTTP /api/search endpoint
	mux, err := viewer.NewServeMux(cfg, st)
	if err != nil {
		t.Fatalf("NewServeMux: %v", err)
	}
	tsrv := httptest.NewServer(mux)
	defer tsrv.Close()

	resp, err := http.Get(tsrv.URL + "/api/search?q=方案细节&type=voice")
	if err != nil {
		t.Fatalf("GET /api/search: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200 from /api/search, got %d", resp.StatusCode)
	}
	var searchPayload struct {
		Total   int `json:"total"`
		Results []struct {
			MediaURL string `json:"media_url"`
			ASRText  string `json:"asr_text"`
		} `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&searchPayload); err != nil {
		t.Fatalf("decode /api/search json: %v", err)
	}
	if searchPayload.Total < 2 || !strings.HasPrefix(searchPayload.Results[0].MediaURL, "/media/voices/") {
		t.Fatalf("unexpected /api/search payload: %+v", searchPayload)
	}

	// 8. Test optional privacy anonymization switch (export-ai --anonymize)
	piiMsg := []model.Message{{
		ConversationID: "conv_alice",
		ServerID:       "srv_alice_010",
		Seq:            10,
		Timestamp:      time.Date(2026, 12, 22, 10, 0, 0, 0, time.Local).Unix(),
		SenderID:       "wxid_alice",
		SenderName:     "Alice",
		Type:           model.MsgText,
		Content:        "我手机号是13812345678，邮箱alice@example.com，微信号wxid_secret999。",
		SourceDevice:   "home_pc",
	}}
	if _, _, _, err := st.UpsertMessagesBatch(ctx, piiMsg); err != nil {
		t.Fatalf("upsert pii msg: %v", err)
	}
	if _, err := aiexport.ExportAllWithOptions(cfg, st, aiexport.ExportOptions{Force: true, Anonymize: true}); err != nil {
		t.Fatalf("export-ai anonymize: %v", err)
	}
	anonMD, err := os.ReadFile(filepath.Join(cfg.AIReadyDir(), "conv_alice", "months", "2026-12.md"))
	if err != nil {
		t.Fatalf("read anonymized md: %v", err)
	}
	anonStr := string(anonMD)
	if strings.Contains(anonStr, "13812345678") || strings.Contains(anonStr, "alice@example.com") || strings.Contains(anonStr, "wxid_secret999") {
		t.Fatalf("anonymized export leaked raw PII:\n%s", anonStr)
	}
	if !strings.Contains(anonStr, "[PHONE_1]") || !strings.Contains(anonStr, "[EMAIL_1]") || !strings.Contains(anonStr, "[WXID_") {
		t.Fatalf("anonymized export missing expected placeholders:\n%s", anonStr)
	}
	if _, err := os.Stat(filepath.Join(cfg.AIReadyDir(), "_anonymize_map.local.json")); err != nil {
		t.Fatalf("expected _anonymize_map.local.json to be created: %v", err)
	}
}
