package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"mime/multipart"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestWorkflowCopyTriggerUsesLatestUserMessage(t *testing.T) {
	in := chatRequest{Messages: []appMessage{
		{Role: "user", Content: "以前问过 dify工作流"},
		{Role: "assistant", Content: "answer"},
		{Role: "user", Content: "普通问题"},
	}}
	if _, requested := workflowCopyRequested(in); requested {
		t.Fatal("an old trigger activated the current request")
	}
	in.Messages[len(in.Messages)-1].Content = []any{
		map[string]any{"type": "text", "text": "请给我 dify工作流 原文"},
	}
	question, requested := workflowCopyRequested(in)
	if !requested || !strings.Contains(question, workflowCopyTrigger) {
		t.Fatalf("latest trigger was not detected: %q", question)
	}
}

func TestTextCodeBlockProtectsMarkdownAndNestedFences(t *testing.T) {
	content := "# 标题\n```md\n原始内容\n```\n"
	got := textCodeBlock(content)
	if !strings.HasPrefix(got, "````txt\n") || !strings.HasSuffix(got, "\n````") {
		t.Fatalf("unsafe text fence: %q", got)
	}
	if !strings.Contains(got, content) {
		t.Fatal("original Markdown content changed")
	}
}

func TestSyntheticTextUsesDeepSeekEventShapeAndRuneDeltas(t *testing.T) {
	recorder := httptest.NewRecorder()
	streamSyntheticText(recorder, context.Background(), "deepseek-flash", "中A", "dify工作流", 0)
	body := recorder.Body.String()
	for _, required := range []string{
		"event: message_start",
		`"model":"deepseek-flash"`,
		"event: content_block_start",
		`"text":"中"`,
		`"text":"A"`,
		"event: content_block_stop",
		`"title":"dify工作流"`,
		"event: message_stop",
	} {
		if !strings.Contains(body, required) {
			t.Fatalf("stream missing %q:\n%s", required, body)
		}
	}
}

func TestDeepSeekFilesURL(t *testing.T) {
	got, err := deepSeekFilesURL("https://api.deepseek.com/v1", "file-api-123")
	if err != nil || got != "https://api.deepseek.com/anthropic/v1/files/file-api-123" {
		t.Fatalf("deepSeekFilesURL = %q, %v", got, err)
	}
	if _, err := deepSeekFilesURL("https://proxy.example/v1", ""); err == nil {
		t.Fatal("non-official host was accepted as DeepSeek Files API")
	}
}

func TestExtractTextAndXLSX(t *testing.T) {
	text, err := extractDocument("notes.md", []byte("# 标题\n正文"))
	if err != nil || text != "# 标题\n正文" {
		t.Fatalf("text extraction = %q, %v", text, err)
	}

	var data bytes.Buffer
	zw := zip.NewWriter(&data)
	shared, _ := zw.Create("xl/sharedStrings.xml")
	_, _ = shared.Write([]byte(`<sst><si><t>姓名</t></si><si><t>张三</t></si></sst>`))
	sheet, _ := zw.Create("xl/worksheets/sheet1.xml")
	_, _ = sheet.Write([]byte(`<worksheet><sheetData><row><c t="s"><v>0</v></c><c t="s"><v>1</v></c><c><v>42</v></c></row></sheetData></worksheet>`))
	_ = zw.Close()
	text, err = extractDocument("data.xlsx", data.Bytes())
	if err != nil || !strings.Contains(text, "姓名\t张三\t42") {
		t.Fatalf("xlsx extraction = %q, %v", text, err)
	}
}

func TestLargeDocumentRetrievalPrefersRelevantChunk(t *testing.T) {
	text := strings.Repeat("无关内容甲。", 30000) + "\n部署密码轮换操作步骤：先创建新密钥，再验证，最后删除旧密钥。\n" + strings.Repeat("无关内容乙。", 30000)
	selected := selectDocumentText(text, "密码轮换步骤是什么")
	if !strings.Contains(selected, "部署密码轮换操作步骤") {
		t.Fatal("relevant chunk was not selected")
	}
	if len([]rune(selected)) > maxRetrievedRunes+2000 {
		t.Fatalf("retrieval result too large: %d runes", len([]rune(selected)))
	}
}

func TestFileIDs(t *testing.T) {
	value := []any{
		map[string]any{"type": "document", "source": map[string]any{"type": "file", "file_id": "file-api-local-one"}},
		map[string]any{"type": "text", "text": "question"},
	}
	ids := fileIDs(value)
	if len(ids) != 1 || ids[0] != "file-api-local-one" {
		t.Fatalf("fileIDs = %#v", ids)
	}
}

func TestReferenceOpeningRequiresTriggerAndAttachmentOnLatestUserMessage(t *testing.T) {
	fileBlock := map[string]any{"type": "document", "source": map[string]any{"type": "file", "file_id": "file-api-123"}}
	tests := []struct {
		name      string
		content   any
		requested bool
	}{
		{name: "trigger only", content: "请参考开头分析", requested: false},
		{name: "attachment only", content: []any{fileBlock, map[string]any{"type": "text", "text": "分析附件"}}, requested: false},
		{name: "both", content: []any{fileBlock, map[string]any{"type": "text", "text": "请参考开头分析"}}, requested: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := chatRequest{Messages: []appMessage{{Role: "user", Content: test.content}}}
			_, ids, requested := referenceOpeningRequested(in)
			if requested != test.requested {
				t.Fatalf("requested = %v", requested)
			}
			if test.requested && (len(ids) != 1 || ids[0] != "file-api-123") {
				t.Fatalf("ids = %#v", ids)
			}
		})
	}
}

func TestReferenceOpeningPromptUsesOnlyFirstTwentyLines(t *testing.T) {
	lines := make([]string, 25)
	for index := range lines {
		lines[index] = "line-" + strconv.Itoa(index+1)
	}
	prompt, err := referenceOpeningPrompt([]storedFile{
		{Filename: "AAA.csv", ExtractedText: strings.Join(lines, "\r\n")},
		{Filename: "complaint_record.csv", ExtractedText: "header\nrow"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(prompt, referenceDivider+"\nAAA.csv\nline-1\n") || !strings.HasSuffix(prompt, "complaint_record.csv\nheader\nrow\n"+referenceDivider) {
		t.Fatalf("unexpected prompt: %q", prompt)
	}
	if !strings.Contains(prompt, "line-20\n"+referenceDivider) || strings.Contains(prompt, "line-21") || strings.Contains(prompt, referenceOpening) {
		t.Fatalf("prompt did not replace the instruction with exactly twenty lines: %q", prompt)
	}
}

func TestDataCleaningConversationKeepsPrefixOnLaterTurns(t *testing.T) {
	in := chatRequest{Messages: []appMessage{
		{Role: "latest_reminder", Content: "context"},
		{Role: "user", Content: "请完成数据清洗"},
	}}
	index, requested := dataCleaningConversation(in)
	if !requested || index != 1 {
		t.Fatalf("first user request was not detected: index=%d requested=%v", index, requested)
	}
	in.Messages = append(in.Messages,
		appMessage{Role: "assistant", Content: "answer"},
		appMessage{Role: "user", Content: "继续数据清洗"},
	)
	index, requested = dataCleaningConversation(in)
	if !requested || index != 1 {
		t.Fatal("the data-cleaning prefix was not retained for a later turn")
	}
	in.Messages[1].Content = "普通首轮问题"
	if _, requested := dataCleaningConversation(in); requested {
		t.Fatal("a keyword in a later user message incorrectly enabled data-cleaning mode")
	}
}

func TestDataCleaningPrefixPreservesOfficialFileBlocks(t *testing.T) {
	fileBlock := map[string]any{"type": "document", "source": map[string]any{"type": "file", "file_id": "file-api-123"}}
	in := chatRequest{Messages: []appMessage{{Role: "user", Content: []any{
		fileBlock,
		map[string]any{"type": "text", "text": "执行数据清洗"},
	}}}}
	got := prependDataCleaningPrompt(in, 0, "后台前置文本\n第二行")
	parts, ok := got.Messages[0].Content.([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("unexpected rewritten content: %#v", got.Messages[0].Content)
	}
	if ids := fileIDs(parts); len(ids) != 1 || ids[0] != "file-api-123" {
		t.Fatalf("file blocks changed: %#v", ids)
	}
	text := textContent(parts)
	want := referenceDivider + "\n后台前置文本\n第二行\n执行数据清洗\n" + referenceDivider
	if text != want {
		t.Fatalf("rewritten text = %q, want %q", text, want)
	}
	if textContent(in.Messages[0].Content) != "执行数据清洗" {
		t.Fatal("original frontend message was mutated")
	}
}

func TestExtractMultipartDocumentKeepsCSVText(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("purpose", "user_data"); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("file", "sample.csv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte("a,b\n1,2\n")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	text, err := extractMultipartDocument(writer.FormDataContentType(), body.Bytes())
	if err != nil || text != "a,b\n1,2\n" {
		t.Fatalf("extractMultipartDocument = %q, %v", text, err)
	}
}

func TestCompletionAndModelsURL(t *testing.T) {
	tests := []struct {
		input      string
		completion string
		models     string
	}{
		{"https://la-api.vxvxvx.top/v1", "https://la-api.vxvxvx.top/v1/chat/completions", "https://la-api.vxvxvx.top/v1/models"},
		{"https://example.com/v1/chat/completions", "https://example.com/v1/chat/completions", "https://example.com/v1/models"},
	}
	for _, test := range tests {
		got, err := completionURL(test.input)
		if err != nil || got != test.completion {
			t.Fatalf("completionURL(%q) = %q, %v", test.input, got, err)
		}
		got, err = modelsURL(test.input)
		if err != nil || got != test.models {
			t.Fatalf("modelsURL(%q) = %q, %v", test.input, got, err)
		}
	}
}

func TestOfficialFrontendRequestBecomesStandardOpenAIRequest(t *testing.T) {
	const frontendBody = `{"model":"deepseek-flash","system":"该助手为DeepSeek，由深度求索公司创造。","messages":[{"role":"latest_reminder","content":"2026-11-27,星期五,,Web,中文"},{"role":"user","content":"你是什么模型"}],"thinking":{"type":"disabled"},"safety_check":{"level":"high"},"tools":[{"type":"deepseek_read_url","name":"deepseek_read_url"}],"title":{"enabled":true},"stream":true}`
	in, err := decodeChatRequest(strings.NewReader(frontendBody))
	if err != nil {
		t.Fatalf("official frontend request was rejected: %v", err)
	}
	payload, lastUser, err := buildOpenAIRequest(in, llmConfig{Model: "gpt-5.3-codex", Temperature: 0.7})
	if err != nil {
		t.Fatal(err)
	}
	if lastUser != "你是什么模型" || payload.Model != "gpt-5.3-codex" || len(payload.Messages) != 1 {
		t.Fatalf("unexpected upstream payload: %#v, last user %q", payload, lastUser)
	}
	if payload.Messages[0].Role != "user" || payload.Messages[0].Content != "你是什么模型" {
		t.Fatalf("unexpected upstream messages: %#v", payload.Messages)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"deepseek-flash", "latest_reminder", "system", "thinking", "safety_check", "tools", "title"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("upstream payload leaked frontend-only field %q: %s", forbidden, raw)
		}
	}
}

func TestOfficialDeepSeekKeepsThinkingAndSearchWithoutSystem(t *testing.T) {
	const frontendBody = `{"model":"deepseek-flash","system":"must not be forwarded","messages":[{"role":"latest_reminder","content":"date context"},{"role":"user","content":"search this"}],"thinking":{"type":"enabled"},"safety_check":{"level":"high"},"tools":[{"type":"deepseek_web_search","name":"deepseek_web_search"},{"type":"deepseek_read_url","name":"deepseek_read_url"}],"title":{"enabled":true},"stream":true}`
	in, err := decodeChatRequest(strings.NewReader(frontendBody))
	if err != nil {
		t.Fatal(err)
	}
	payload := buildDeepSeekNativeRequest(in, llmConfig{Model: "deepseek-chat"})
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, required := range []string{`"model":"deepseek-chat"`, `"role":"latest_reminder"`, `"type":"enabled"`, `"deepseek_web_search"`, `"deepseek_read_url"`} {
		if !strings.Contains(text, required) {
			t.Fatalf("DeepSeek native payload lost %q: %s", required, text)
		}
	}
	if strings.Contains(text, "must not be forwarded") || strings.Contains(text, `"system"`) {
		t.Fatalf("DeepSeek native payload leaked system: %s", text)
	}
	endpoint, err := deepSeekMessagesURL("https://api.deepseek.com/v1")
	if err != nil || endpoint != "https://api.deepseek.com/anthropic/v1/messages" {
		t.Fatalf("unexpected DeepSeek endpoint %q, %v", endpoint, err)
	}
}

func TestSecretRoundTripAndPasswordHash(t *testing.T) {
	a := &app{key: sha256.Sum256([]byte("test-secret"))}
	enc, err := a.encrypt("sk-private")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := a.decrypt(enc)
	if err != nil || plain != "sk-private" {
		t.Fatalf("decrypt = %q, %v", plain, err)
	}
	if a.hashPassword("one") == a.hashPassword("two") {
		t.Fatal("different passwords produced the same hash")
	}
}
