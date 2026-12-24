package store

import (
	"strings"
	"testing"
)

func TestApplyExternalCardMarkup(t *testing.T) {
	t.Run("bitable_workflow_card", func(t *testing.T) {
		raw := `<card title="【捞月狗】用户赠送【能攻】【善守】两个礼物时未显示特效">
报障人：@黎欣欣(ou_8959de5a34ec5d57bdbed8e92b8465a7)
平台名称：捞月狗
问题发生系统：Android
版本：703
具体卡顿问题：用户赠送了两个礼物时未显示特效
[查看详情](https://laoyuegou.feishu.cn/record/W0lOrenyleyElMcIKVVcdKuVnzc?ccm_open_type=im_card_workflow_button)
---
来自 [报障归纳](https://laoyuegou.feishu.cn/base/EHzJbcxeTaTjNXsgc1mca9Xbncf?ccm_open_type=im_card_workflow_link)
</card>`
		card := &ExternalCard{Platform: "lark", ReadOnly: true}
		if !ApplyExternalCardMarkup(card, raw) {
			t.Fatal("expected <card> markup to be parsed")
		}
		if card.Title != "【捞月狗】用户赠送【能攻】【善守】两个礼物时未显示特效" {
			t.Fatalf("unexpected title: %q", card.Title)
		}
		if strings.Contains(card.Body, "<card") || strings.Contains(card.Body, "</card>") {
			t.Fatalf("card wrapper leaked into body: %q", card.Body)
		}
		if strings.Contains(card.Body, "ou_8959de5a34ec5d57bdbed8e92b8465a7") {
			t.Fatalf("mention open_id should be stripped from body: %q", card.Body)
		}
		if !strings.Contains(card.Body, "报障人：@黎欣欣") {
			t.Fatalf("expected cleaned mention in body: %q", card.Body)
		}
		// 独立按钮行抽进 Links，不留在正文中重复显示
		if strings.Contains(card.Body, "[查看详情]") {
			t.Fatalf("standalone button link should be extracted out of body: %q", card.Body)
		}
		if len(card.Links) != 1 || card.Links[0].Label != "查看详情" || !strings.HasPrefix(card.Links[0].URL, "https://laoyuegou.feishu.cn/record/") {
			t.Fatalf("unexpected extracted links: %+v", card.Links)
		}
		// 句内链接保留在正文中，且分隔线前后带空行避免触发 Setext H2
		if !strings.Contains(card.Body, "\n\n---\n\n来自 [报障归纳](https://laoyuegou.feishu.cn/base/") {
			t.Fatalf("expected spaced horizontal rule and inline footer link, got:\n%s", card.Body)
		}
	})

	t.Run("rich_markdown_with_subtitle_and_special_attrs", func(t *testing.T) {
		raw := `<card title="延迟 > 500ms &quot;紧急&quot; 告警" subtitle="prod · cluster-a">
**改动要点**
- 保留列表与 ` + "`code`" + `
[工单](https://ops.example.com/1) | [危险](javascript:alert(1))
---
</card>`
		card := &ExternalCard{}
		if !ApplyExternalCardMarkup(card, raw) {
			t.Fatal("expected <card> markup with subtitle to be parsed")
		}
		if card.Title != `延迟 > 500ms "紧急" 告警` {
			t.Fatalf("unexpected title: %q", card.Title)
		}
		if card.Subtitle != "prod · cluster-a" {
			t.Fatalf("unexpected subtitle: %q", card.Subtitle)
		}
		if len(card.Links) != 1 || card.Links[0].URL != "https://ops.example.com/1" {
			t.Fatalf("unsafe javascript link must be stripped, got: %+v", card.Links)
		}
		// 末尾孤立分隔线应被裁掉
		if strings.HasSuffix(card.Body, "---") {
			t.Fatalf("trailing horizontal rule should be trimmed: %q", card.Body)
		}
	})

	t.Run("plain_text_not_card_markup", func(t *testing.T) {
		card := &ExternalCard{}
		if ApplyExternalCardMarkup(card, "普通纯文本降级快照") {
			t.Fatal("plain text without <card> tag should not match")
		}
	})

	t.Run("truncated_without_closing_tag_and_self_closing", func(t *testing.T) {
		c1 := &ExternalCard{}
		if !ApplyExternalCardMarkup(c1, "<card title=\"被截断卡片\">\n第一行内容") {
			t.Fatal("truncated card markup should still parse")
		}
		if c1.Title != "被截断卡片" || c1.Body != "第一行内容" {
			t.Fatalf("unexpected truncated card: %+v", c1)
		}
		c2 := &ExternalCard{}
		if !ApplyExternalCardMarkup(c2, `<card title="仅标题"/>`) {
			t.Fatal("self-closing card markup should parse")
		}
		if c2.Title != "仅标题" || c2.Body != "" {
			t.Fatalf("unexpected self-closing card: %+v", c2)
		}
		c3 := &ExternalCard{}
		if !ApplyExternalCardMarkup(c3, "<card title=\"截断闭标签\">\n正文最后一行\n</ca…") {
			t.Fatal("truncated close tag should still parse")
		}
		if c3.Body != "正文最后一行" {
			t.Fatalf("truncated closing tag fragment should be stripped, got %q", c3.Body)
		}
	})

	t.Run("preserve_markdown_tables_and_fenced_code_blocks", func(t *testing.T) {
		raw := "<card title=\"报错 \"code=500\" 路径 C:\\new\\test 排查\">\n" +
			"| 链接 |\n" +
			"| --- |\n" +
			"| [文档](https://example.com/doc) |\n\n" +
			"```yaml\n" +
			"---\n" +
			"owner: @alice(ou_abc123)\n" +
			"\n" +
			"[not-a-button](https://example.com/in-code)\n" +
			"```\n" +
			"[外部按钮](https://example.com/btn)\n" +
			"</card>"
		card := &ExternalCard{}
		if !ApplyExternalCardMarkup(card, raw) {
			t.Fatal("expected card markup to parse")
		}
		wantTitle := `报错 "code=500" 路径 C:\new\test 排查`
		if card.Title != wantTitle {
			t.Fatalf("title = %q, want %q", card.Title, wantTitle)
		}
		if !strings.Contains(card.Body, "| [文档](https://example.com/doc) |") {
			t.Fatalf("markdown table row must not be stripped as button link:\n%s", card.Body)
		}
		if !strings.Contains(card.Body, "```yaml\n---\nowner: @alice(ou_abc123)\n\n[not-a-button](https://example.com/in-code)\n```") {
			t.Fatalf("fenced code block content must stay intact:\n%s", card.Body)
		}
		if len(card.Links) != 1 || card.Links[0].URL != "https://example.com/btn" {
			t.Fatalf("expected only standalone button link extracted, got %+v", card.Links)
		}
	})
}

func TestNormalizeExternalCardLegacySnapshot(t *testing.T) {
	legacy := &ExternalCard{
		Platform:    "lark",
		Source:      "多维表格助手",
		Body:        "<card title=\"旧卡片标题\">\n报障人：@张三(ou_abc123)\n[查看详情](https://example.com/r/1)\n</card>",
		Degraded:    true,
		DegradeNote: ExternalCardTextSnapshotDegradeNote,
		ReadOnly:    true,
	}
	NormalizeExternalCard(legacy)

	if legacy.Title != "旧卡片标题" {
		t.Fatalf("expected title restored, got %q", legacy.Title)
	}
	if legacy.Body != "报障人：@张三" {
		t.Fatalf("unexpected normalized body: %q", legacy.Body)
	}
	if len(legacy.Links) != 1 || legacy.Links[0].URL != "https://example.com/r/1" {
		t.Fatalf("unexpected links: %+v", legacy.Links)
	}
	if legacy.Degraded || legacy.DegradeNote != "" {
		t.Fatalf("expected redundant text-snapshot degrade note cleared, got degraded=%v note=%q", legacy.Degraded, legacy.DegradeNote)
	}
	if !strings.HasPrefix(legacy.Fallback, "<card title=") {
		t.Fatalf("expected original snapshot preserved in fallback, got %q", legacy.Fallback)
	}

	// 二次调用保持幂等
	NormalizeExternalCard(legacy)
	if legacy.Title != "旧卡片标题" || legacy.Body != "报障人：@张三" || len(legacy.Links) != 1 {
		t.Fatalf("NormalizeExternalCard should be idempotent, got %+v", legacy)
	}
}
