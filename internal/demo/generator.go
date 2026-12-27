package demo

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"time"
)

type GenSummary struct {
	PhoneDir     string
	CompanyPCDir string
}

// Generate creates a realistic two-device multi-month sample dataset with overlapping
// and device-unique messages plus valid playable WAV, viewable PNG, and TXT/CSV files.
func Generate(importsRoot string) (*GenSummary, error) {
	phoneDir := filepath.Join(importsRoot, "demo_phone")
	companyDir := filepath.Join(importsRoot, "demo_company_pc")
	for _, d := range []string{
		filepath.Join(phoneDir, "media"),
		filepath.Join(companyDir, "media"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}

	// Create valid synthetic media files
	voice1Phone := filepath.Join(phoneDir, "media", "voice_plan_nov.wav")
	voice2Phone := filepath.Join(phoneDir, "media", "voice_confirm_dec.wav")
	voice3PC := filepath.Join(companyDir, "media", "voice_office_dec.wav")
	if err := writeSineWAV(voice1Phone, 440, 1); err != nil {
		return nil, err
	}
	if err := writeSineWAV(voice2Phone, 523, 2); err != nil {
		return nil, err
	}
	if err := writeSineWAV(voice3PC, 659, 1); err != nil {
		return nil, err
	}

	// Identical image on both devices to verify SHA-256 single-copy deduplication
	imgSharedPhone := filepath.Join(phoneDir, "media", "whiteboard_nov.png")
	imgSharedPC := filepath.Join(companyDir, "media", "whiteboard_nov_copy.png")
	imgDecPhone := filepath.Join(phoneDir, "media", "screenshot_dec.png")
	if err := writeSamplePNG(imgSharedPhone, 240, 140, color.RGBA{45, 130, 210, 255}); err != nil {
		return nil, err
	}
	if err := writeSamplePNG(imgSharedPC, 240, 140, color.RGBA{45, 130, 210, 255}); err != nil {
		return nil, err
	}
	if err := writeSamplePNG(imgDecPhone, 260, 160, color.RGBA{30, 175, 95, 255}); err != nil {
		return nil, err
	}

	docPhone := filepath.Join(phoneDir, "media", "meeting_notes.txt")
	docPC := filepath.Join(companyDir, "media", "q4_budget.csv")
	if err := os.WriteFile(docPhone, []byte("2026-11 项目同步纪要\n1. 先跑通小样本备份和AI分析流水线。\n2. 语音转写优先保证中文精度，支持断点续传。\n"), 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(docPC, []byte("item,owner,status\n归档引擎,我,已完成\nGPU语音转写,Alice,待测试\n"), 0o644); err != nil {
		return nil, err
	}

	nov1 := time.Date(2026, 11, 18, 10, 15, 0, 0, time.Local).Unix()
	dec1 := time.Date(2026, 12, 20, 14, 30, 0, 0, time.Local).Unix()

	// 1) Phone export: WeFlow ChatLab JSONL format (conv_alice + conv_project_group)
	aliceLines := []any{
		map[string]any{
			"chatlab": map[string]any{"version": "0.0.2", "exported_at": time.Now().Unix(), "generator": "WeFlow"},
			"meta":    map[string]any{"id": "conv_alice", "name": "Alice（示例好友）", "platform": "wechat", "kind": "private"},
			"members": []map[string]any{
				{"id": "wxid_me", "name": "我", "is_self": true},
				{"id": "wxid_alice", "name": "Alice", "is_self": false},
			},
		},
		// Shared message (also appears on company_pc -> must deduplicate!)
		map[string]any{
			"id": 1, "server_id": "srv_alice_001", "timestamp": nov1,
			"sender": "wxid_alice", "type": "text",
			"content": "下周我们把项目资料汇总一下，周末我把手机里的语音也整理进去。",
		},
		// Phone-only voice message in Nov
		map[string]any{
			"id": 2, "server_id": "srv_alice_002", "timestamp": nov1 + 95,
			"sender": "wxid_me", "type": "voice", "duration": 8,
			"media_path": "media/voice_plan_nov.wav",
		},
		// Shared image (also referenced on company_pc -> single-copy SHA256 dedup!)
		map[string]any{
			"id": 3, "server_id": "srv_alice_003", "timestamp": nov1 + 210,
			"sender": "wxid_alice", "type": "image",
			"media_path": "media/whiteboard_nov.png",
		},
		// Phone-only document in Nov
		map[string]any{
			"id": 4, "server_id": "srv_alice_004", "timestamp": nov1 + 400,
			"sender": "wxid_me", "type": "file",
			"media_path": "media/meeting_notes.txt", "file_name": "meeting_notes.txt",
		},
		// Dec messages on phone
		map[string]any{
			"id": 5, "server_id": "srv_alice_005", "timestamp": dec1,
			"sender": "wxid_alice", "type": "voice", "duration": 14,
			"media_path": "media/voice_confirm_dec.wav",
		},
		map[string]any{
			"id": 6, "server_id": "srv_alice_006", "timestamp": dec1 + 120,
			"sender": "wxid_me", "type": "image",
			"media_path": "media/screenshot_dec.png",
			"reply_to":   "srv_alice_005",
		},
	}
	if err := writeJSONLLines(filepath.Join(phoneDir, "conv_alice.jsonl"), aliceLines); err != nil {
		return nil, err
	}

	groupLines := []any{
		map[string]any{
			"chatlab": map[string]any{"version": "0.0.2", "exported_at": time.Now().Unix(), "generator": "WeFlow"},
			"meta":    map[string]any{"id": "conv_project_group", "name": "开源工具讨论群（示例）", "platform": "wechat", "kind": "group"},
			"members": []map[string]any{
				{"id": "wxid_me", "name": "我", "is_self": true},
				{"id": "wxid_bob", "name": "Bob", "is_self": false},
			},
		},
		map[string]any{
			"id": 1, "server_id": "srv_grp_001", "timestamp": dec1 + 600,
			"sender": "wxid_bob", "type": "text",
			"content": "大家觉得用 Go 单文件做微信归档工具怎么样？",
		},
		map[string]any{
			"id": 2, "server_id": "srv_grp_002", "timestamp": dec1 + 660,
			"sender": "wxid_me", "type": "text",
			"content": "非常轻量，单文件 exe 零依赖，而且 20G 媒体按哈希去重很稳。",
		},
	}
	if err := writeJSONLLines(filepath.Join(phoneDir, "conv_project_group.jsonl"), groupLines); err != nil {
		return nil, err
	}

	// 2) Company PC export: sjzar/chatlog JSON format (overlaps srv_alice_001 & srv_alice_003,
	//    plus adds company-PC-only messages srv_alice_007 & srv_alice_008!)
	pcExport := map[string]any{
		"talker":     "conv_alice",
		"talkerName": "Alice（示例好友）",
		"kind":       "private",
		"messages": []map[string]any{
			{
				"server_id":  "srv_alice_001",
				"seq":        1,
				"time":       time.Unix(nov1, 0).Format(time.RFC3339),
				"talker":     "conv_alice",
				"sender":     "wxid_alice",
				"senderName": "Alice",
				"type":       1,
				"content":    "下周我们把项目资料汇总一下，周末我把手机里的语音也整理进去。",
			},
			{
				"server_id":  "srv_alice_003",
				"seq":        3,
				"time":       time.Unix(nov1+210, 0).Format(time.RFC3339),
				"talker":     "conv_alice",
				"sender":     "wxid_alice",
				"senderName": "Alice",
				"type":       3,
				"media_path": "media/whiteboard_nov_copy.png",
			},
			// Company-PC-only messages (missed on phone or only received on office PC)
			{
				"server_id":  "srv_alice_007",
				"seq":        7,
				"time":       time.Unix(dec1+300, 0).Format(time.RFC3339),
				"talker":     "conv_alice",
				"sender":     "wxid_alice",
				"senderName": "Alice",
				"type":       49,
				"contents":   map[string]any{"path": "media/q4_budget.csv", "title": "q4_budget.csv"},
			},
			{
				"server_id":  "srv_alice_008",
				"seq":        8,
				"time":       time.Unix(dec1+360, 0).Format(time.RFC3339),
				"talker":     "conv_alice",
				"sender":     "wxid_me",
				"senderName": "我",
				"isSelf":     true,
				"type":       34,
				"duration":   6,
				"media_path": "media/voice_office_dec.wav",
			},
		},
	}
	rawPC, err := json.MarshalIndent(pcExport, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(companyDir, "conv_alice_chatlog.json"), rawPC, 0o644); err != nil {
		return nil, err
	}

	return &GenSummary{
		PhoneDir:     phoneDir,
		CompanyPCDir: companyDir,
	}, nil
}

func writeJSONLLines(path string, items []any) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, it := range items {
		b, err := json.Marshal(it)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(f, string(b)); err != nil {
			return err
		}
	}
	return nil
}

// writeSineWAV writes a valid 16kHz 16-bit mono PCM WAV file playable in browsers.
func writeSineWAV(path string, freqHz float64, seconds int) error {
	sampleRate := 16000
	numSamples := sampleRate * seconds
	dataSize := numSamples * 2

	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	// RIFF header
	_, _ = f.Write([]byte("RIFF"))
	_ = binary.Write(f, binary.LittleEndian, uint32(36+dataSize))
	_, _ = f.Write([]byte("WAVE"))
	// fmt chunk
	_, _ = f.Write([]byte("fmt "))
	_ = binary.Write(f, binary.LittleEndian, uint32(16))
	_ = binary.Write(f, binary.LittleEndian, uint16(1)) // PCM
	_ = binary.Write(f, binary.LittleEndian, uint16(1)) // mono
	_ = binary.Write(f, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(f, binary.LittleEndian, uint32(sampleRate*2))
	_ = binary.Write(f, binary.LittleEndian, uint16(2))
	_ = binary.Write(f, binary.LittleEndian, uint16(16))
	// data chunk
	_, _ = f.Write([]byte("data"))
	_ = binary.Write(f, binary.LittleEndian, uint32(dataSize))

	buf := make([]byte, dataSize)
	for i := 0; i < numSamples; i++ {
		val := int16(8000 * math.Sin(2*math.Pi*freqHz*float64(i)/float64(sampleRate)))
		binary.LittleEndian.PutUint16(buf[i*2:], uint16(val))
	}
	_, err = f.Write(buf)
	return err
}

func writeSamplePNG(path string, w, h int, c color.RGBA) error {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if (x/20+y/20)%2 == 0 {
				img.SetRGBA(x, y, c)
			} else {
				img.SetRGBA(x, y, color.RGBA{245, 247, 250, 255})
			}
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, img)
}
