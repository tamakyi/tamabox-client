package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

const localBackupFormat = "tamabox-local-backup"

// localBackup 是用户主动选择的本地归档，不包含客户端设备密钥、密码、TOTP
// 或任何后台管理凭据；仍包含提问和私聊原文，因此文件本身需要妥善保管。
type localBackup struct {
	Format     string                     `json:"format"`
	Version    int                        `json:"version"`
	ExportedAt time.Time                  `json:"exported_at"`
	Server     string                     `json:"server"`
	Profile    *clientProfile             `json:"profile,omitempty"`
	Settings   *clientSettings            `json:"settings,omitempty"`
	Insights   *clientInsights            `json:"insights,omitempty"`
	Questions  []clientQuestionDetail     `json:"questions"`
	Chats      []clientConversationDetail `json:"chats"`
	Votes      []localBackupVote          `json:"votes"`
	// Incomplete/Missing 标记备份不完整及缺失项；只要有任何缺项，UI 必须明确提示
	// “不完整/失败”，绝不能显示为成功。旧版本客户端没有这两个字段，可正常读取。
	Incomplete bool     `json:"incomplete,omitempty"`
	Missing    []string `json:"missing,omitempty"`
}

type localBackupVote struct {
	Vote         clientVoteDetail `json:"vote"`
	ResultsCSV   string           `json:"results_csv,omitempty"`
	ResultsError string           `json:"results_error,omitempty"`
}

func defaultBackupFileName(now time.Time) string {
	return "tamabox-backup-" + now.Local().Format("20060102-150405") + ".json"
}

// buildLocalBackup 读取当前站点的全部提问、追问、私聊、投票及设置快照。列表接口
// 每页最多 100 条，这里按游标翻完，再逐条读取详情，避免只备份当前屏幕的一页。
func buildLocalBackup(ctx context.Context, api *clientAPI, server string, profile *clientProfile, progress func(string)) (*localBackup, error) {
	b := &localBackup{
		Format:     localBackupFormat,
		Version:    1,
		ExportedAt: time.Now(),
		Server:     server,
		Profile:    profile,
		Questions:  []clientQuestionDetail{},
		Chats:      []clientConversationDetail{},
		Votes:      []localBackupVote{},
	}
	report := func(format string, args ...interface{}) {
		if progress != nil {
			progress(fmt.Sprintf(format, args...))
		}
	}

	report("正在读取设置快照…")
	if settings, err := api.GetSettings(ctx); err == nil {
		b.Settings = settings
	}
	if insights, err := api.Insights(ctx); err == nil {
		b.Insights = insights
	}

	report("正在读取提问列表…")
	questionCursor := ""
	for {
		res, err := api.ListQuestions(ctx, clientQuestionListFilter{Limit: 100, Cursor: questionCursor})
		if err != nil {
			return nil, fmt.Errorf("读取提问列表: %w", err)
		}
		for _, item := range res.Items {
			report("正在导出提问 #%d…", item.ID)
			detail, err := api.GetQuestion(ctx, item.ID)
			if err != nil {
				return nil, fmt.Errorf("读取提问 #%d: %w", item.ID, err)
			}
			b.Questions = append(b.Questions, *detail)
		}
		if !res.HasMore || res.NextCursor == "" {
			break
		}
		questionCursor = res.NextCursor
	}

	report("正在读取私聊列表…")
	chatCursor := ""
	for {
		res, err := api.ListChats(ctx, chatCursor, 100)
		if err != nil {
			return nil, fmt.Errorf("读取私聊列表: %w", err)
		}
		for _, item := range res.Items {
			report("正在导出私聊 %s…", shortToken(item.Token))
			detail, err := api.GetChat(ctx, item.Token)
			if err != nil {
				return nil, fmt.Errorf("读取私聊 %s: %w", shortToken(item.Token), err)
			}
			b.Chats = append(b.Chats, *detail)
		}
		if !res.HasMore || res.NextCursor == "" {
			break
		}
		chatCursor = res.NextCursor
	}

	report("正在读取投票列表…")
	voteCursor := ""
	for {
		res, err := api.ListVotes(ctx, "", voteCursor, 100)
		if err != nil {
			return nil, fmt.Errorf("读取投票列表: %w", err)
		}
		for _, item := range res.Items {
			report("正在导出投票「%s」…", item.Title)
			detail, err := api.GetVote(ctx, item.ID)
			if err != nil {
				return nil, fmt.Errorf("读取投票 #%d: %w", item.ID, err)
			}
			bv := localBackupVote{Vote: *detail}
			if item.SubmissionCount > 0 {
				if csv, err := api.VoteExportCSV(ctx, item.ID); err != nil {
					bv.ResultsError = err.Error()
					b.Incomplete = true
					b.Missing = append(b.Missing, fmt.Sprintf("投票 #%d「%s」的结果 CSV：%s", item.ID, item.Title, err.Error()))
				} else {
					bv.ResultsCSV = string(csv)
				}
			}
			b.Votes = append(b.Votes, bv)
		}
		if !res.HasMore || res.NextCursor == "" {
			break
		}
		voteCursor = res.NextCursor
	}
	report("正在写入备份文件…")
	return b, nil
}

func marshalLocalBackup(b *localBackup) ([]byte, error) {
	if b == nil {
		return nil, fmt.Errorf("没有可导出的备份")
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}
