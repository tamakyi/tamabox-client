//go:build windows

package main

import (
	"strings"
	"testing"
	"time"
)

func TestParseNotificationTarget(t *testing.T) {
	cases := []struct {
		raw       string
		question  uint
		chatToken string
	}{
		{"https://box.example.com/_/alice/42", 42, ""},
		{"https://box.example.com/_/alice/42?from=notify", 42, ""},
		{"https://box.example.com/questions/9", 9, ""},
		{"https://box.example.com/_/alice/chat/tok_abc123", 0, "tok_abc123"},
		{"https://box.example.com/user/questions", 0, ""},
		{"native://app/update", 0, ""},
		{"", 0, ""},
	}
	for _, tc := range cases {
		qid, token := parseNotificationTarget(tc.raw)
		if qid != tc.question || token != tc.chatToken {
			t.Errorf("parseNotificationTarget(%q) = (%d,%q), want (%d,%q)", tc.raw, qid, token, tc.question, tc.chatToken)
		}
	}
}

func TestFormatChatTranscript(t *testing.T) {
	ts := time.Date(2026, 12, 22, 10, 30, 0, 0, time.UTC)
	msgs := []clientChatMessage{
		{ID: 1, Mine: false, Content: "在吗", CreatedAt: ts},
		{ID: 2, Mine: true, Content: "在的", Images: []string{"https://cdn.example/a.png"}, CreatedAt: ts.Add(time.Minute)},
		{ID: 3, Mine: false, Blocked: true, CreatedAt: ts.Add(2 * time.Minute)},
	}
	out := formatChatTranscript(msgs)
	for _, want := range []string{"[对方]", "在吗", "[我]", "在的", "[图片] https://cdn.example/a.png", "对方消息已被拉黑隐藏"} {
		if !strings.Contains(out, want) {
			t.Errorf("transcript missing %q:\n%s", want, out)
		}
	}
	if got := formatChatTranscript(nil); got != "（暂无消息）" {
		t.Fatalf("empty transcript = %q", got)
	}
}

func TestOneLineAndBytesFormat(t *testing.T) {
	if got := oneLine(" 你好\r\n世界 \n"); got != "你好 世界" {
		t.Fatalf("oneLine = %q", got)
	}
	if got := formatBytesUI(0); got != "0 B" {
		t.Fatalf("formatBytesUI(0) = %q", got)
	}
	if got := formatBytesUI(1536); got != "1.5 KB" {
		t.Fatalf("formatBytesUI(1536) = %q", got)
	}
}

func TestUIListSelectionLifecycle(t *testing.T) {
	l := newUIList(64, "empty")
	fired := 0
	l.CurrentIndexChanged().Attach(func() { fired++ })
	l.SetItems([]uiListItem{{Title: "a"}, {Title: "b"}})
	if l.CurrentIndex() != -1 {
		t.Fatalf("new list selection = %d, want -1", l.CurrentIndex())
	}
	if err := l.SetCurrentIndex(1); err != nil {
		t.Fatalf("SetCurrentIndex(1): %v", err)
	}
	if l.CurrentIndex() != 1 || fired != 1 {
		t.Fatalf("after select: index=%d fired=%d", l.CurrentIndex(), fired)
	}
	if err := l.SetCurrentIndex(1); err != nil || fired != 1 {
		t.Fatalf("same selection should not re-fire: err=%v fired=%d", err, fired)
	}
	if err := l.SetCurrentIndex(9); err == nil || l.CurrentIndex() != 1 {
		t.Fatalf("out-of-range selection should fail without changing index: err=%v index=%d", err, l.CurrentIndex())
	}
	if err := l.SetCurrentIndex(-1); err != nil || fired != 2 {
		t.Fatalf("clear selection: err=%v fired=%d", err, fired)
	}
	if err := l.SetCurrentIndex(0); err != nil {
		t.Fatal(err)
	}
	l.SetItems([]uiListItem{{Title: "c"}})
	if l.CurrentIndex() != -1 {
		t.Fatalf("SetItems should clear stale selection, got %d", l.CurrentIndex())
	}
	if fired != 3 {
		t.Fatalf("SetItems only resets, must not publish selection: fired=%d", fired)
	}
}

func TestQuestionListRowMapping(t *testing.T) {
	now := time.Date(2026, 12, 22, 17, 0, 0, 0, time.Local)
	rows := []clientQuestionListItem{
		{ID: 7, Content: "第一行\n第二行", IsPrivate: true, IsPinned: true, ReportCount: 2, CreatedAt: now},
		{ID: 8, Content: "已经回答", IsAnswered: true, IsRead: true, CreatedAt: now},
	}
	items := questionUIItems(rows)
	if len(items) != 2 {
		t.Fatalf("got %d items", len(items))
	}
	first := items[0]
	if first.Kicker != "#7" || first.Title != "第一行 第二行" || !first.Emphasize || first.Trailing == "" {
		t.Fatalf("unexpected first row: %+v", first)
	}
	chips := make(map[string]uiChipTone, len(first.Chips))
	for _, c := range first.Chips {
		chips[c.Text] = c.Tone
	}
	if chips["待回答"] != uiChipWarn || chips["未读"] != uiChipAccent || chips["置顶"] != uiChipNeutral || chips["私密"] != uiChipNeutral {
		t.Fatalf("unexpected chips: %+v", chips)
	}
	if _, ok := chips["举报 2"]; !ok || chips["举报 2"] != uiChipDanger {
		t.Fatalf("missing report chip: %+v", chips)
	}
	second := items[1]
	if second.Emphasize {
		t.Fatalf("answered+read row should be de-emphasized: %+v", second)
	}
	if len(second.Chips) != 1 || second.Chips[0].Text != "已回答" || second.Chips[0].Tone != uiChipSuccess {
		t.Fatalf("unexpected answered chips: %+v", second.Chips)
	}
}

func TestChatAndVoteRowMapping(t *testing.T) {
	now := time.Now()
	chatModel := conversationModel{list: newUIList(60, "")}
	chatModel.setRows([]clientConversationListItem{
		{Token: "a", FirstMessage: "你好", MessageCount: 3, MaxMessages: 50, IsBlocked: true, CreatedAt: now},
		{Token: "b", MessageCount: 1, MaxMessages: 50, IsClosed: true, CreatedAt: now},
	})
	chatItems := chatModel.list.items
	if len(chatItems) != 2 || chatItems[0].Chips[0].Text != "已拉黑" || chatItems[0].Chips[0].Tone != uiChipDanger {
		t.Fatalf("unexpected blocked chat row: %+v", chatItems)
	}
	if chatItems[1].Title != "（无文字消息）" || chatItems[1].Chips[0].Text != "已关闭" {
		t.Fatalf("unexpected closed chat row: %+v", chatItems[1])
	}

	voteModel := voteListModel{list: newUIList(64, "")}
	start := now.Add(-time.Hour)
	voteModel.setRows([]clientVoteSummary{
		{ID: 5, Title: "标题", Type: "multiple", EffectiveStatus: "published", StartAt: &start, SubmissionCount: 12, OptionCount: 4},
		{ID: 6, Title: "草稿", Type: "form", EffectiveStatus: "draft"},
	})
	voteItems := voteModel.list.items
	if len(voteItems) != 2 || voteItems[0].Kicker != "#5" || voteItems[0].Chips[0].Text != "多选" || voteItems[0].Chips[1].Text != "进行中" {
		t.Fatalf("unexpected vote row: %+v", voteItems[0])
	}
	if voteItems[1].Trailing != "未设开始" || voteItems[1].Chips[0].Text != "表单" || voteItems[1].Chips[1].Text != "草稿" {
		t.Fatalf("unexpected draft vote row: %+v", voteItems[1])
	}
}
