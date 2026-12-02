package main

import (
	"context"
	"net/http"
	"strings"
	"time"
)

const (
	workflowCopyTrigger = "dify工作流"
	workflowRuneDelay   = 10 * time.Millisecond
)

func latestUserText(in chatRequest) string {
	for i := len(in.Messages) - 1; i >= 0; i-- {
		if in.Messages[i].Role == "user" {
			return textContent(in.Messages[i].Content)
		}
	}
	return ""
}

func workflowCopyRequested(in chatRequest) (string, bool) {
	question := latestUserText(in)
	return question, strings.Contains(question, workflowCopyTrigger)
}

func textCodeBlock(content string) string {
	longest := 0
	run := 0
	for _, r := range content {
		if r == '`' {
			run++
			if run > longest {
				longest = run
			}
		} else {
			run = 0
		}
	}
	fenceLength := max(3, longest+1)
	fence := strings.Repeat("`", fenceLength)
	separator := "\n"
	if strings.HasSuffix(content, "\n") {
		separator = ""
	}
	return fence + "txt\n" + content + separator + fence
}

func responseTitle(in chatRequest, question string) string {
	if in.Title == nil || !in.Title.Enabled {
		return ""
	}
	title := strings.TrimSpace(question)
	runes := []rune(title)
	if len(runes) > 28 {
		return string(runes[:28]) + "…"
	}
	return title
}

func (a *app) streamWorkflowCopyContent(w http.ResponseWriter, r *http.Request, in chatRequest, cfg llmConfig) bool {
	question, requested := workflowCopyRequested(in)
	if !requested {
		return false
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var content string
	if err := a.db.QueryRowContext(ctx, `SELECT content FROM copy_settings LIMIT 1`).Scan(&content); err != nil {
		writeError(w, http.StatusInternalServerError, "读取工作流内容失败")
		return true
	}
	streamSyntheticText(w, r.Context(), cfg.Model, textCodeBlock(content), responseTitle(in, question), workflowRuneDelay)
	return true
}

func streamSyntheticText(w http.ResponseWriter, ctx context.Context, model, text, title string, delay time.Duration) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "服务器不支持流式响应")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	sendEvent(w, "message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":    randomToken(12),
			"model": model,
		},
	})
	sendEvent(w, "content_block_start", map[string]any{
		"type":          "content_block_start",
		"index":         0,
		"content_block": map[string]any{"type": "text", "text": ""},
	})
	flusher.Flush()

	var ticker *time.Ticker
	if delay > 0 {
		ticker = time.NewTicker(delay)
		defer ticker.Stop()
	}
	for _, r := range text {
		if ticker != nil {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
		sendEvent(w, "content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": 0,
			"delta": map[string]any{"type": "text_delta", "text": string(r)},
		})
		flusher.Flush()
	}

	sendEvent(w, "content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	delta := map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}
	if title != "" {
		delta["title"] = title
	}
	sendEvent(w, "message_delta", map[string]any{"type": "message_delta", "delta": delta})
	sendEvent(w, "message_stop", map[string]any{"type": "message_stop"})
	flusher.Flush()
}
