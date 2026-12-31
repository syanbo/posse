package history

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func b64str(s string) string {
	return base64.StdEncoding.EncodeToString([]byte(s))
}

func TestChatImagesClaude(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "claude.jsonl")

	png1 := "PNG-DATA-ONE-" + strings.Repeat("A", 128)
	jpg2 := "JPG-DATA-TWO-" + strings.Repeat("B", 128)
	queued := "PNG-QUEUED-" + strings.Repeat("Q", 64)
	toolA := "TOOL-IMG-A"
	topB := "TOP-IMG-B"
	toolC := "TOOL-IMG-C"
	pure := "PURE-ONLY-IMG"

	imgBlock := func(media, data string) string {
		return fmt.Sprintf(`{"type":"image","source":{"type":"base64","media_type":"%s","data":"%s"}}`, media, b64str(data))
	}

	lines := []string{
		// TC-H01: 普通用户多图 base64
		`{"type":"user","uuid":"u-multi","timestamp":"2026-12-31T04:00:00Z","message":{"content":[{"type":"text","text":"[Image #1] [Image #2] 这个mcp 帮我清理一下"},` +
			imgBlock("image/png", png1) + `,` + imgBlock("image/jpeg", jpg2) + `]}}`,
		// TC-H02: queued_command 带图
		`{"type":"attachment","uuid":"u-queue","timestamp":"2026-12-31T04:01:00Z","attachment":{"type":"queued_command","commandMode":"prompt","origin":{"kind":"human"},"prompt":[{"type":"text","text":"[Image #1] 排队清理"},` +
			imgBlock("image/png", queued) + `]}}`,
		// TC-H03: 单行混排 tool_result 图片与顶层 image
		`{"type":"assistant","uuid":"a-t1","message":{"content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"/tmp/a.png"}},{"type":"tool_use","id":"t2","name":"Read","input":{"file_path":"/tmp/c.png"}}]}}`,
		`{"type":"user","uuid":"u-mix","message":{"content":[` +
			`{"type":"tool_result","tool_use_id":"t1","content":[` + imgBlock("image/png", toolA) + `]},` +
			imgBlock("image/png", topB) + `,` +
			`{"type":"tool_result","tool_use_id":"t2","content":[` + imgBlock("image/png", toolC) + `]}]}}`,
		// TC-H04: 纯图消息 + compactSummary 忽略 base64 + 坏数据容错
		`{"type":"user","uuid":"u-pure","message":{"content":[` + imgBlock("image/webp", pure) + `]}}`,
		`{"type":"user","uuid":"u-compact","isCompactSummary":true,"message":{"content":[` + imgBlock("image/png", "compact-skip") + `]}}`,
		`{"type":"user","uuid":"u-bad","message":{"content":[{"type":"text","text":"坏图容错"},{"type":"image","source":{"type":"base64","media_type":"application/pdf","data":"` + b64str("pdf") + `"}},{"type":"image","source":{"type":"base64","media_type":"image/png","data":""}},` + imgBlock("image/png", "after-bad") + `]}}`,
	}
	writeFile(t, path, lines...)

	// 验证 ReadChatTail、ReadChatSince、ReadChatNew 三条路径一致
	tail, err := ReadChatTail("claude", "", path, 40, 0)
	if err != nil {
		t.Fatal(err)
	}
	sincePage, ok, err := ReadChatSince("claude", "", path, 0, 200, 32<<20)
	if err != nil || !ok {
		t.Fatalf("ReadChatSince ok=%v err=%v", ok, err)
	}
	newMsgs, _, err := ReadChatNew("claude", path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(tail.Messages) != len(sincePage.Messages) || len(tail.Messages) != len(newMsgs) {
		t.Fatalf("count mismatch tail=%d since=%d new=%d", len(tail.Messages), len(sincePage.Messages), len(newMsgs))
	}
	// 三条读取路径产出的 Embedded 元数据必须逐字段完全一致。
	for i := range tail.Messages {
		tm, sm, nm := tail.Messages[i], sincePage.Messages[i], newMsgs[i]
		if len(tm.Blocks) != len(sm.Blocks) || len(tm.Blocks) != len(nm.Blocks) {
			t.Fatalf("msg[%d] block count mismatch: tail=%d since=%d new=%d", i, len(tm.Blocks), len(sm.Blocks), len(nm.Blocks))
		}
		for bi := range tm.Blocks {
			tb, sb, nb := tm.Blocks[bi].Embedded, sm.Blocks[bi].Embedded, nm.Blocks[bi].Embedded
			if (tb == nil) != (sb == nil) || (tb == nil) != (nb == nil) {
				t.Fatalf("msg[%d] block[%d] embedded nil mismatch", i, bi)
			}
			if tb != nil && (*tb != *sb || *tb != *nb) {
				t.Fatalf("msg[%d] block[%d] embedded mismatch: tail=%+v since=%+v new=%+v", i, bi, *tb, *sb, *nb)
			}
		}
	}

	byID := map[string]ChatMessage{}
	for _, m := range tail.Messages {
		byID[m.ID] = m
	}

	// wire JSON 不得包含原始 base64
	wire, _ := json.Marshal(tail.Messages)
	if bytes.Contains(wire, []byte(b64str(png1))) || bytes.Contains(wire, []byte(b64str(jpg2))) {
		t.Fatal("ChatMessage JSON leaked raw base64 payload")
	}

	// TC-H01
	uMulti := byID["u-multi"]
	var multiImgs []ChatBlock
	for _, b := range uMulti.Blocks {
		if b.Type == "image-ref" {
			multiImgs = append(multiImgs, b)
		}
	}
	if len(multiImgs) != 2 || multiImgs[0].Embedded == nil || multiImgs[1].Embedded == nil {
		t.Fatalf("u-multi images = %+v", multiImgs)
	}
	if multiImgs[0].Embedded.Scope != ChatImageScopeTop || multiImgs[0].Embedded.ImageIndex != 0 || multiImgs[1].Embedded.ImageIndex != 1 {
		t.Fatalf("u-multi embeds = %+v %+v", multiImgs[0].Embedded, multiImgs[1].Embedded)
	}
	for i, want := range []string{png1, jpg2} {
		got, err := ReadChatImageContext(context.Background(), path, *multiImgs[i].Embedded, 1<<20)
		if err != nil || string(got) != want {
			t.Fatalf("read u-multi[%d] = %q, %v", i, got, err)
		}
	}

	// TC-H02
	uQueue := byID["u-queue"]
	if uQueue.Role != "user" || len(uQueue.Blocks) != 2 || uQueue.Blocks[1].Embedded == nil {
		t.Fatalf("u-queue = %+v", uQueue)
	}
	gotQueued, err := ReadChatImageContext(context.Background(), path, *uQueue.Blocks[1].Embedded, 1<<20)
	if err != nil || string(gotQueued) != queued {
		t.Fatalf("read u-queue = %q, %v", gotQueued, err)
	}

	// TC-H03: 混排隔离 + ImageScanner 零回归
	uMix := byID["u-mix"]
	var mixTop *ChatImageEmbed
	for _, b := range uMix.Blocks {
		if b.Type == "image-ref" && b.Embedded != nil {
			mixTop = b.Embedded
		}
	}
	if mixTop == nil || mixTop.Scope != ChatImageScopeTop || mixTop.ImageIndex != 0 {
		t.Fatalf("u-mix top embed = %+v", mixTop)
	}
	gotTop, err := ReadChatImageContext(context.Background(), path, *mixTop, 1<<20)
	if err != nil || string(gotTop) != topB {
		t.Fatalf("u-mix top image = %q (want %q), err=%v", gotTop, topB, err)
	}
	scanned, err := NewImageScanner("claude", path).ScanContext(context.Background())
	if err != nil || len(scanned) != 2 {
		t.Fatalf("ImageScanner regression: len=%d err=%v", len(scanned), err)
	}
	for i, want := range []string{toolA, toolC} {
		gotTool, err := ReadToolImageContext(context.Background(), path, scanned[i], 1<<20)
		if err != nil || string(gotTool) != want {
			t.Fatalf("ImageScanner read[%d] = %q (want %q), err=%v", i, gotTool, want, err)
		}
	}

	// TC-H04: 纯图、compact、坏图后下标对齐
	if uPure, ok := byID["u-pure"]; !ok || uPure.Role != "user" || len(uPure.Blocks) != 1 || uPure.Blocks[0].Embedded == nil {
		t.Fatalf("u-pure = %+v", uPure)
	} else {
		gotPure, err := ReadChatImageContext(context.Background(), path, *uPure.Blocks[0].Embedded, 1<<20)
		if err != nil || string(gotPure) != pure {
			t.Fatalf("read u-pure = %q, %v", gotPure, err)
		}
	}
	if _, ok := byID["u-compact"]; ok {
		t.Fatal("compactSummary base64 image should not be emitted")
	}
	uBad := byID["u-bad"]
	var badImgs []ChatBlock
	for _, b := range uBad.Blocks {
		if b.Type == "image-ref" {
			badImgs = append(badImgs, b)
		}
	}
	if len(badImgs) != 1 || badImgs[0].Embedded == nil || badImgs[0].Embedded.ImageIndex != 2 {
		t.Fatalf("u-bad image index drift: %+v", badImgs)
	}
	gotAfterBad, err := ReadChatImageContext(context.Background(), path, *badImgs[0].Embedded, 1<<20)
	if err != nil || string(gotAfterBad) != "after-bad" {
		t.Fatalf("read u-bad after-bad = %q, %v", gotAfterBad, err)
	}
}

func TestChatImagesCodexLegacyAndPaginated(t *testing.T) {
	dir := t.TempDir()

	// TC-H05 & TC-H06: 非 paginated + 正文含 "paginated" 不误判 + https/data 混排下标对齐
	legacy := filepath.Join(dir, "legacy.jsonl")
	img1 := "CODEX-LEGACY-1"
	img2 := "CODEX-LEGACY-2"
	pureImg := "CODEX-PURE-IMG"
	writeFile(t, legacy,
		`{"type":"session_meta","payload":{"id":"s-leg","cwd":"/work"}}`,
		`{"timestamp":"2026-12-30T10:00:00Z","type":"response_item","payload":{"type":"message","id":"m-word","role":"user","content":[{"type":"input_text","text":"请解释 \"paginated\" 参数的含义"}]}}`,
		`{"timestamp":"2026-12-30T10:00:01Z","type":"response_item","payload":{"type":"message","id":"m-img","role":"user","content":[`+
			`{"type":"input_text","text":"<image name=[Image #1] path=\"/tmp/gone-1.png\">"},`+
			`{"type":"input_image","image_url":"data:image/png;base64,`+b64str(img1)+`"},`+
			`{"type":"input_text","text":"</image>"},`+
			`{"type":"input_text","text":"[Image #1] 核实"}]}}`,
		`{"timestamp":"2026-12-30T10:00:02Z","type":"response_item","payload":{"type":"message","id":"m-mixurl","role":"user","content":[`+
			`{"type":"input_image","image_url":"https://example.com/a.png"},`+
			`{"type":"input_image","image_url":"data:image/jpeg;base64,`+b64str(img2)+`"},`+
			`{"type":"input_text","text":"对照"}]}}`,
		`{"timestamp":"2026-12-30T10:00:03Z","type":"response_item","payload":{"type":"message","id":"m-pure","role":"user","content":[`+
			`{"type":"input_image","image_url":"data:image/png;base64,`+b64str(pureImg)+`"}]}}`,
	)
	page, err := ReadChatTail("codex", "", legacy, 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Messages) != 4 {
		t.Fatalf("legacy expected 4 messages (must not misdetect paginated), got %d: %+v", len(page.Messages), page.Messages)
	}
	mImg := page.Messages[1]
	if len(mImg.Blocks) != 2 || mImg.Blocks[0].Type != "image-ref" || mImg.Blocks[0].Embedded == nil || mImg.Blocks[0].Path != "/tmp/gone-1.png" {
		t.Fatalf("legacy m-img blocks = %+v", mImg.Blocks)
	}
	if mImg.Blocks[1].Type != "text" || mImg.Blocks[1].Text != "[Image #1] 核实" {
		t.Fatalf("legacy m-img text leaked tag: %+v", mImg.Blocks[1])
	}
	if got, err := ReadChatImageContext(context.Background(), legacy, *mImg.Blocks[0].Embedded, 1<<20); err != nil || string(got) != img1 {
		t.Fatalf("read legacy img1 = %q, %v", got, err)
	}
	// https + data 混排，第二张的 ImageIndex 必须为 1
	mMix := page.Messages[2]
	if len(mMix.Blocks) != 3 || mMix.Blocks[0].URL != "https://example.com/a.png" || mMix.Blocks[1].Embedded == nil || mMix.Blocks[1].Embedded.ImageIndex != 1 {
		t.Fatalf("legacy m-mixurl blocks = %+v", mMix.Blocks)
	}
	if got, err := ReadChatImageContext(context.Background(), legacy, *mMix.Blocks[1].Embedded, 1<<20); err != nil || string(got) != img2 {
		t.Fatalf("read legacy img2 = %q, %v", got, err)
	}
	// 纯图消息保留
	mPure := page.Messages[3]
	if mPure.Role != "user" || len(mPure.Blocks) != 1 || mPure.Blocks[0].Embedded == nil {
		t.Fatalf("legacy m-pure = %+v", mPure)
	}
	if got, err := ReadChatImageContext(context.Background(), legacy, *mPure.Blocks[0].Embedded, 1<<20); err != nil || string(got) != pureImg {
		t.Fatalf("read legacy pure = %q, %v", got, err)
	}

	// TC-H07: paginated 双形态 + 页首截断前探 + ReadChatSince/ReadChatNew 切开兜底
	paged := filepath.Join(dir, "paged.jsonl")
	pImg1 := "CODEX-PAGED-CLIPBOARD"
	pImg2 := "CODEX-PAGED-DIRECT-ITEM"
	pLines := []string{
		`{"type":"session_meta","payload":{"id":"s-pg","history_mode":"paginated"}}`,
		`{"timestamp":"2026-12-31T04:47:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u0","content":[{"type":"text","text":"上一轮"}]}}}`,
		`{"timestamp":"2026-12-31T04:47:02.216Z","type":"response_item","payload":{"type":"message","id":"resp-u1","role":"user","content":[` +
			`{"type":"input_text","text":"<image name=[Image #1] path=\"/var/folders/x/codex-clipboard-1.png\">"},` +
			`{"type":"input_image","image_url":"data:image/png;base64,` + b64str(pImg1) + `","detail":"original"},` +
			`{"type":"input_text","text":"</image>"},{"type":"input_text","text":"[Image #1] 这个mcp 帮我清理一下"}]}}`,
		`{"timestamp":"2026-12-31T04:47:02.217Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[` +
			`{"type":"local_image","path":"/var/folders/x/codex-clipboard-1.png"},` +
			`{"type":"text","text":"[Image #1] 这个mcp 帮我清理一下"}]}}}`,
		`{"timestamp":"2026-12-31T04:47:09Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"a1","content":[{"type":"Text","text":"收到"}]}}}`,
		`{"timestamp":"2026-12-31T04:48:00Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u2","content":[` +
			`{"type":"text","text":"这个呢"},` +
			`{"type":"image","image_url":"data:image/jpeg;base64,` + b64str(pImg2) + `"}]}}}`,
	}
	writeFile(t, paged, pLines...)

	// 全页读取：只产 4 条消息（u0, u1, a1, u2），绝不产出重复的 resp-u1
	fullPage, err := ReadChatTail("codex", "", paged, 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(fullPage.Messages) != 4 || fullPage.Messages[1].ID != "u1" || fullPage.Messages[3].ID != "u2" {
		t.Fatalf("paged full messages = %+v", fullPage.Messages)
	}
	u1 := fullPage.Messages[1]
	if len(u1.Blocks) != 2 || u1.Blocks[0].Type != "image-ref" || u1.Blocks[0].Embedded == nil {
		t.Fatalf("paged u1 not attached embedded image: %+v", u1.Blocks)
	}
	if got, err := ReadChatImageContext(context.Background(), paged, *u1.Blocks[0].Embedded, 1<<20); err != nil || string(got) != pImg1 {
		t.Fatalf("read paged u1 = %q, %v", got, err)
	}
	// 形态 2：UserMessage 直传 type=="image"
	u2 := fullPage.Messages[3]
	if len(u2.Blocks) != 2 || u2.Blocks[1].Type != "image-ref" || u2.Blocks[1].Embedded == nil || u2.Blocks[1].Embedded.Scope != ChatImageScopeCodexItem {
		t.Fatalf("paged u2 direct image = %+v", u2.Blocks)
	}
	if got, err := ReadChatImageContext(context.Background(), paged, *u2.Blocks[1].Embedded, 1<<20); err != nil || string(got) != pImg2 {
		t.Fatalf("read paged u2 = %q, %v", got, err)
	}

	// 倒序翻页页首恰好切在 u1（limit=3 返回 u1, a1, u2，未倒序扫到 resp-u1），靠前探补挂
	cutPage, err := ReadChatTail("codex", "", paged, 3, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(cutPage.Messages) != 3 || cutPage.Messages[0].ID != "u1" || cutPage.Messages[0].Blocks[0].Embedded == nil {
		t.Fatalf("paged boundary probe failed: %+v", cutPage.Messages)
	}
	if got, err := ReadChatImageContext(context.Background(), paged, *cutPage.Messages[0].Blocks[0].Embedded, 1<<20); err != nil || string(got) != pImg1 {
		t.Fatalf("read paged boundary u1 = %q, %v", got, err)
	}

	// ReadChatSince & ReadChatNew 恰好从 u1 行首开始（since 在 response_item 之后），靠前探补挂
	sinceCut, ok, err := ReadChatSince("codex", "", paged, u1.Offset, 50, 32<<20)
	if err != nil || !ok || len(sinceCut.Messages) != 3 || sinceCut.Messages[0].Blocks[0].Embedded == nil {
		t.Fatalf("ReadChatSince cut probe failed: ok=%v err=%v msgs=%+v", ok, err, sinceCut.Messages)
	}
	newCut, _, err := ReadChatNew("codex", paged, u1.Offset)
	if err != nil || len(newCut) != 3 || newCut[0].Blocks[0].Embedded == nil {
		t.Fatalf("ReadChatNew cut probe failed: err=%v msgs=%+v", err, newCut)
	}

	// P1-4 + P2-4 回归：
	// 1. 前导空行不影响 codexPaginated 判断；
	// 2. image_url 尾随空格仍能被 decodeDataURL 读回；
	// 3. 页内后一轮缺少配套 response_item 的 UserMessage 绝不跨 floorOff 串挂上一轮图片；
	// 4. 中间元数据行含字面量 "UserMessage" 不误断前探；
	// 5. ReadChatTailBudget(Units > 0) 同样准确挂接内嵌定位。
	pagedGuard := filepath.Join(dir, "codex-paged-guard.jsonl")
	imgTurn1 := "TURN1-PNG-BYTES"
	writeFile(t, pagedGuard,
		"",
		`{"timestamp":"2026-12-30T11:00:00Z","type":"session_meta","payload":{"id":"s-guard","history_mode":"paginated"}}`,
		`{"timestamp":"2026-12-30T11:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,`+b64str(imgTurn1)+` "}]}}`,
		`{"timestamp":"2026-12-30T11:00:01Z","type":"event_msg","payload":{"type":"token_count","note":"mentioning UserMessage literally"}}`,
		`{"timestamp":"2026-12-30T11:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"g-u1","content":[{"type":"local_image","path":"/tmp/t1.png"},{"type":"text","text":"第一轮图"}]}}}`,
		`{"timestamp":"2026-12-30T11:00:03Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"g-a1","content":[{"type":"Text","text":"收到"}]}}}`,
		`{"timestamp":"2026-12-30T11:00:04Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"g-u2","content":[{"type":"local_image","path":"/tmp/t2-missing.png"},{"type":"text","text":"第二轮无内嵌图"}]}}}`,
	)
	guardPage, err := ReadChatTailBudget("codex", "", pagedGuard, 20, 0, ChatPageBudget{Units: 20, MaxRaw: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(guardPage.Messages) != 3 {
		t.Fatalf("guardPage len = %d, want 3: %+v", len(guardPage.Messages), guardPage.Messages)
	}
	// g-u1 必须透过含 "UserMessage" 字面量的 token_count 行挂接到 imgTurn1，且带尾随空格能读回
	if guardPage.Messages[0].Blocks[0].Embedded == nil {
		t.Fatalf("g-u1 failed to attach across metadata line: %+v", guardPage.Messages[0])
	}
	gotT1, err := ReadChatImageContext(context.Background(), pagedGuard, *guardPage.Messages[0].Blocks[0].Embedded, 1<<20)
	if err != nil || string(gotT1) != imgTurn1 {
		t.Fatalf("read g-u1 with trailing space = %q, %v", gotT1, err)
	}
	// g-u2 缺少配套 response_item，绝不可跨轮串挂第一轮图片
	if guardPage.Messages[2].Blocks[0].Embedded != nil {
		t.Fatalf("g-u2 cross-turn leaked turn1 embedded image: %+v", guardPage.Messages[2].Blocks[0])
	}
}

func TestChatImagesZstAndCancellation(t *testing.T) {
	dir := t.TempDir()
	rawPath := filepath.Join(dir, "raw.jsonl")
	zstPath := filepath.Join(dir, "rollout.jsonl.zst")

	imgs := []string{"ZST-IMG-0", "ZST-IMG-1", "ZST-IMG-2"}
	var lines []string
	lines = append(lines, `{"type":"session_meta","payload":{"id":"s-zst"}}`)
	for i, data := range imgs {
		lines = append(lines, fmt.Sprintf(`{"timestamp":"2026-12-30T10:00:0%dZ","type":"response_item","payload":{"type":"message","id":"z%d","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,%s"},{"type":"input_text","text":"图 %d"}]}}`, i, i, b64str(data), i))
	}
	rawBytes := []byte(strings.Join(lines, "\n") + "\n")
	if err := os.WriteFile(rawPath, rawBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	var comp bytes.Buffer
	enc, err := zstd.NewWriter(&comp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := enc.Write(rawBytes); err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(zstPath, comp.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	page, err := ReadChatTail("codex", "", zstPath, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Messages) != 3 {
		t.Fatalf("zst messages = %d", len(page.Messages))
	}
	for i, want := range imgs {
		emb := page.Messages[i].Blocks[0].Embedded
		if emb == nil {
			t.Fatalf("zst[%d] missing embedded", i)
		}
		got, err := ReadChatImageContext(context.Background(), zstPath, *emb, 1<<20)
		if err != nil || string(got) != want {
			t.Fatalf("zst read[%d] = %q, %v", i, got, err)
		}
	}

	// 已取消 ctx 应立即返回 context.Canceled
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadChatImageContext(ctx, zstPath, *page.Messages[2].Blocks[0].Embedded, 1<<20); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx err = %v, want context.Canceled", err)
	}

	// P1-8：验证 skipBytesContext 在流式跳读中途收到 ctx 取消后立刻终止并返回 context.Canceled。
	midCtx, midCancel := context.WithCancel(context.Background())
	reads := 0
	err = skipBytesContext(midCtx, readerFunc(func(p []byte) (int, error) {
		reads++
		if reads == 2 {
			midCancel()
		}
		return len(p), nil
	}), 512<<10)
	if !errors.Is(err, context.Canceled) || reads > 3 {
		t.Fatalf("mid-skip cancel: err=%v reads=%d, want context.Canceled within 3 reads", err, reads)
	}
}

type readerFunc func([]byte) (int, error)

func (fn readerFunc) Read(p []byte) (int, error) { return fn(p) }

func TestChatImagesCursorAndGrok(t *testing.T) {
	dir := t.TempDir()

	// TC-H09: Cursor / Grok 2.x <image_files>（带和不带 <user_query>，含空格与括号，路径无需存在）
	// 同时验证 P1-7：用户正文内粘贴的 <image_files> 不误提取、正文中间的 [Image] 不误删、无 <user_query> 时剥离 <timestamp>。
	cursorPath := filepath.Join(dir, "cursor.jsonl")
	writeFile(t, cursorPath,
		`{"role":"user","message":{"content":[{"type":"text","text":"[Image]\n<image_files>\nThe following images were provided by the user and saved to disk for future use:\n1. /tmp/nonexistent/shot 1 (a).png\n2. /tmp/nonexistent/shot 2.webp\n</image_files>\n<timestamp>Thursday, Dec 3, 2026, 3:42 PM (UTC+8)</timestamp>\n<user_query>\n[Image #1] [Image #2] 理解一下\n</user_query>"}]}}`,
		`{"role":"user","message":{"content":[{"type":"text","text":"[Image]\n<image_files>\n1. /tmp/nonexistent/no-query.png\n</image_files>\n直接看这张图\n[Image]\n保留这行"}]}}`,
		`{"role":"user","message":{"content":[{"type":"text","text":"<user_query>\n日志里出现 <image_files>\n1. /etc/passwd\n</image_files> 不应提取\n</user_query>"}]}}`,
	)
	cPage, err := ReadChatTail("cursor", "", cursorPath, 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(cPage.Messages) != 3 {
		t.Fatalf("cursor msgs = %+v", cPage.Messages)
	}
	m0 := cPage.Messages[0]
	if len(m0.Blocks) != 3 || m0.Blocks[0].Path != "/tmp/nonexistent/shot 1 (a).png" || m0.Blocks[1].Path != "/tmp/nonexistent/shot 2.webp" || m0.Blocks[2].Text != "[Image #1] [Image #2] 理解一下" {
		t.Fatalf("cursor m0 = %+v", m0.Blocks)
	}
	m1 := cPage.Messages[1]
	if len(m1.Blocks) != 2 || m1.Blocks[0].Path != "/tmp/nonexistent/no-query.png" || m1.Blocks[1].Text != "直接看这张图\n[Image]\n保留这行" || strings.Contains(m1.Blocks[1].Text, "<image_files>") {
		t.Fatalf("cursor m1 = %+v", m1.Blocks)
	}
	m2 := cPage.Messages[2]
	if len(m2.Blocks) != 1 || m2.Blocks[0].Type != "text" {
		t.Fatalf("pasted <image_files> inside <user_query> must not emit image-ref: %+v", m2.Blocks)
	}

	// P1-7：grokChatSeg 无 <user_query> 时同时剥离 <image_files> 与 <timestamp>。
	var gseg grokChatSeg
	gseg.role = "user"
	gseg.text.WriteString("[Image]\n<image_files>\n1. /tmp/grok-seg.png\n</image_files>\n<timestamp>Thu, Dec 31, 2026</timestamp>\n只保留正文")
	if gm := gseg.message(); gm == nil || len(gm.Blocks) != 2 || gm.Blocks[0].Path != "/tmp/grok-seg.png" || gm.Blocks[1].Text != "只保留正文" {
		t.Fatalf("grokChatSeg message = %+v", gm)
	}

	// TC-H10: Grok 1.x chat_history.jsonl 合并去重 + 纯图 + synthetic 过滤
	grokDir := filepath.Join(dir, "grok-snap")
	if err := os.MkdirAll(grokDir, 0o755); err != nil {
		t.Fatal(err)
	}
	chatHist := filepath.Join(grokDir, "chat_history.jsonl")
	grokImg := "GROK-USER-EMBEDDED"
	writeFile(t, chatHist,
		`{"type":"user","synthetic_reason":"system_reminder","content":[{"type":"text","text":"[Image extracted]"},{"type":"image","url":"data:image/png;base64,`+b64str("synth")+`"}]}`,
		`{"type":"user","content":[{"type":"text","text":"<image_files>\n1. /tmp/grok-asset-1.png\n</image_files>\n\n<user_query>\n[Image #1] 看看\n</user_query>"},{"type":"image","url":"data:image/png;base64,`+b64str(grokImg)+`"}]}`,
		`{"type":"user","content":[{"type":"text","text":"<image_files>\n1. /tmp/grok-only-disk.png\n</image_files>"}]}`,
	)
	gPage, err := ReadChatTail("grok", "", chatHist, 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(gPage.Messages) != 2 {
		t.Fatalf("grok snapshot expected 2 msgs (synthetic filtered, pure image kept), got %+v", gPage.Messages)
	}
	gm0 := gPage.Messages[0]
	// 同行 <image_files> 与内嵌 image 合并成 1 个 image-ref，不双显
	if len(gm0.Blocks) != 2 || gm0.Blocks[0].Type != "image-ref" || gm0.Blocks[0].Path != "/tmp/grok-asset-1.png" || gm0.Blocks[0].Embedded == nil || gm0.Blocks[0].Embedded.Scope != ChatImageScopeGrokUser || gm0.Blocks[1].Text != "[Image #1] 看看" {
		t.Fatalf("grok gm0 = %+v", gm0.Blocks)
	}
	if got, err := ReadChatImageContext(context.Background(), chatHist, *gm0.Blocks[0].Embedded, 1<<20); err != nil || string(got) != grokImg {
		t.Fatalf("read grok user image = %q, %v", got, err)
	}
	gm1 := gPage.Messages[1]
	if len(gm1.Blocks) != 1 || gm1.Blocks[0].Type != "image-ref" || gm1.Blocks[0].Path != "/tmp/grok-only-disk.png" {
		t.Fatalf("grok pure disk image gm1 = %+v", gm1.Blocks)
	}

	// Grok updates.jsonl <image_files>
	updDir := filepath.Join(dir, "grok-upd")
	if err := os.MkdirAll(updDir, 0o755); err != nil {
		t.Fatal(err)
	}
	updChat := filepath.Join(updDir, "chat_history.jsonl")
	writeFile(t, updChat, `{}`)
	writeFile(t, filepath.Join(updDir, "updates.jsonl"),
		`{"timestamp":1790000100,"params":{"update":{"sessionUpdate":"user_message_chunk","content":{"text":"<image_files>\n1. /tmp/grok-upd-1.png\n</image_files>\n<user_query>\n[Image #1] 查下\n</user_query>"}}}}`,
	)
	uPage, err := ReadChatTail("grok", "", updChat, 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(uPage.Messages) != 1 || len(uPage.Messages[0].Blocks) != 2 || uPage.Messages[0].Blocks[0].Path != "/tmp/grok-upd-1.png" || uPage.Messages[0].Blocks[1].Text != "[Image #1] 查下" {
		t.Fatalf("grok updates = %+v", uPage.Messages)
	}
}

func TestChatImagesLineHashAndChunkBoundary(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "boundary.jsonl")

	// TC-H11: 跨 64KB 边界 + CRLF 换行 + 超大单行 + 覆写后返回 ErrImageChanged
	bigPayload := strings.Repeat("Z", 96<<10)
	pad := strings.Repeat("p", 70<<10)
	content := `{"type":"user","uuid":"u0","message":{"content":"` + pad + `"}}` + "\r\n" +
		`{"type":"user","uuid":"u1","message":{"content":[{"type":"text","text":"big"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + b64str(bigPayload) + `"}}]}}` + "\r\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	tail, err := ReadChatTail("claude", "", path, 10, 0)
	if err != nil || len(tail.Messages) != 2 {
		t.Fatalf("tail = %+v %v", tail, err)
	}
	since, ok, err := ReadChatSince("claude", "", path, 0, 10, 32<<20)
	if err != nil || !ok || len(since.Messages) != 2 {
		t.Fatalf("since = %+v ok=%v err=%v", since, ok, err)
	}
	embTail := tail.Messages[1].Blocks[1].Embedded
	embSince := since.Messages[1].Blocks[1].Embedded
	if embTail == nil || embSince == nil || *embTail != *embSince {
		t.Fatalf("embed mismatch tail=%+v since=%+v", embTail, embSince)
	}
	got, err := ReadChatImageContext(context.Background(), path, *embTail, 1<<20)
	if err != nil || string(got) != bigPayload {
		t.Fatalf("read boundary big image len=%d err=%v", len(got), err)
	}

	// 等长覆写该行（替换成不同数据），旧 LineHash 必须拒绝串图
	replaced := strings.Replace(content, b64str(bigPayload), b64str(strings.Repeat("Y", 96<<10)), 1)
	if err := os.WriteFile(path, []byte(replaced), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadChatImageContext(context.Background(), path, *embTail, 1<<20); !errors.Is(err, ErrImageChanged) {
		t.Fatalf("overwritten line err = %v, want ErrImageChanged", err)
	}
}
