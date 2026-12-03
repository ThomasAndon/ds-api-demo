package main

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
)

const (
	maxUploadBytes    = 64 << 20
	maxExpandedBytes  = 128 << 20
	fullDocumentRunes = 120000
	chunkRunes        = 4000
	maxRetrievedRunes = 48000
	filesBeta         = "files-api-2025-04-14"
	referenceOpening  = "参考开头"
	referenceDivider  = "——————"
)

type storedFile struct {
	ID            string
	ProfileID     int64
	StorageKind   string
	Filename      string
	MIMEType      string
	SizeBytes     int64
	ExtractedText string
}

func deepSeekFilesURL(raw, id string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" || !strings.EqualFold(u.Hostname(), "api.deepseek.com") {
		return "", errors.New("invalid DeepSeek URL")
	}
	u.Path = "/anthropic/v1/files"
	if id != "" {
		u.Path += "/" + url.PathEscape(id)
	}
	u.RawPath, u.RawQuery, u.Fragment = "", "", ""
	return u.String(), nil
}

func (a *app) uploadFile(w http.ResponseWriter, r *http.Request) {
	cfg, err := a.readConfig(r.Context())
	if err != nil || cfg.APIKey == "" {
		writeError(w, http.StatusServiceUnavailable, "文件服务暂不可用")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes+(1<<20))
	if isOfficialDeepSeek(cfg.BaseURL) {
		a.uploadDeepSeekFile(w, r, cfg)
		return
	}
	a.uploadLocalFile(w, r, cfg)
}

func (a *app) uploadDeepSeekFile(w http.ResponseWriter, r *http.Request, cfg llmConfig) {
	endpoint, err := deepSeekFilesURL(cfg.BaseURL, "")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "文件服务配置无效")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxUploadBytes+(1<<20)+1))
	if err != nil || len(body) > maxUploadBytes+(1<<20) {
		writeError(w, http.StatusRequestEntityTooLarge, "file too large")
		return
	}
	extractedText, _ := extractMultipartDocument(r.Header.Get("Content-Type"), body)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "创建文件请求失败")
		return
	}
	req.Header.Set("Content-Type", r.Header.Get("Content-Type"))
	setDeepSeekFileHeaders(req, cfg.APIKey)
	resp, err := a.httpClient.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, "连接文件服务失败")
		return
	}
	defer resp.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		writeError(w, http.StatusBadGateway, "读取文件服务响应失败")
		return
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var item struct {
			ID       string `json:"id"`
			Filename string `json:"filename"`
			MIMEType string `json:"mime_type"`
			Size     int64  `json:"size_bytes"`
		}
		if json.Unmarshal(responseBody, &item) == nil && item.ID != "" {
			_, _ = a.db.ExecContext(r.Context(), `INSERT INTO uploaded_files(id,profile_id,storage_kind,filename,mime_type,size_bytes,extracted_text) VALUES(?,?,?,?,?,?,?) ON DUPLICATE KEY UPDATE profile_id=VALUES(profile_id),storage_kind=VALUES(storage_kind),filename=VALUES(filename),mime_type=VALUES(mime_type),size_bytes=VALUES(size_bytes),extracted_text=VALUES(extracted_text)`, item.ID, cfg.ProfileID, "deepseek", item.Filename, item.MIMEType, item.Size, extractedText)
		}
	}
	copyUpstreamResponse(w, resp, responseBody)
}

func extractMultipartDocument(contentType string, body []byte) (string, error) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return "", errors.New("invalid multipart upload")
	}
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		if part.FormName() != "file" {
			part.Close()
			continue
		}
		filename := part.FileName()
		data, readErr := io.ReadAll(io.LimitReader(part, maxUploadBytes+1))
		part.Close()
		if readErr != nil || len(data) > maxUploadBytes {
			return "", errors.New("file too large")
		}
		return extractDocument(filename, data)
	}
	return "", errors.New("file part not found")
}

func setDeepSeekFileHeaders(req *http.Request, apiKey string) {
	req.Header.Set("x-api-key", apiKey)
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("anthropic-beta", filesBeta)
}

func copyUpstreamResponse(w http.ResponseWriter, resp *http.Response, body []byte) {
	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/json; charset=utf-8"
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

func (a *app) uploadLocalFile(w http.ResponseWriter, r *http.Request, cfg llmConfig) {
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		writeError(w, http.StatusBadRequest, "You have uploaded an invalid file")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "You have uploaded an invalid file")
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxUploadBytes+1))
	if err != nil || len(data) > maxUploadBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "file too large")
		return
	}
	text, err := extractDocument(header.Filename, data)
	if err != nil || strings.TrimSpace(text) == "" {
		writeError(w, http.StatusBadRequest, "You have uploaded an unsupported file")
		return
	}
	id := "file-api-local-" + randomToken(18)
	mimeType := header.Header.Get("Content-Type")
	if mimeType == "" {
		mimeType = http.DetectContentType(data)
	}
	_, err = a.db.ExecContext(r.Context(), `INSERT INTO uploaded_files(id,profile_id,storage_kind,filename,mime_type,size_bytes,extracted_text) VALUES(?,?,?,?,?,?,?)`, id, cfg.ProfileID, "local", filepath.Base(header.Filename), mimeType, len(data), text)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "保存文件失败")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": id, "type": "file", "size_bytes": len(data), "created_at": "", "filename": filepath.Base(header.Filename), "mime_type": mimeType,
	})
}

func (a *app) deleteFile(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "invalid file id")
		return
	}
	var item storedFile
	err := a.db.QueryRowContext(r.Context(), `SELECT id,profile_id,storage_kind,filename,mime_type,size_bytes,COALESCE(extracted_text,'') FROM uploaded_files WHERE id=?`, id).Scan(&item.ID, &item.ProfileID, &item.StorageKind, &item.Filename, &item.MIMEType, &item.SizeBytes, &item.ExtractedText)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusInternalServerError, "删除文件失败")
		return
	}
	if err == nil && item.StorageKind == "local" {
		_, _ = a.db.ExecContext(r.Context(), `DELETE FROM uploaded_files WHERE id=?`, id)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var cfg llmConfig
	if err == nil {
		cfg, err = a.readProfileConfig(r.Context(), item.ProfileID)
	} else {
		cfg, err = a.readConfig(r.Context())
	}
	if err != nil || !isOfficialDeepSeek(cfg.BaseURL) || cfg.APIKey == "" {
		writeError(w, http.StatusNotFound, "file data not found for file_id")
		return
	}
	endpoint, _ := deepSeekFilesURL(cfg.BaseURL, id)
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodDelete, endpoint, nil)
	setDeepSeekFileHeaders(req, cfg.APIKey)
	resp, err := a.httpClient.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, "删除文件失败")
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		_, _ = a.db.ExecContext(r.Context(), `DELETE FROM uploaded_files WHERE id=?`, id)
	}
	copyUpstreamResponse(w, resp, body)
}

// buildOpenAIRequestWithFiles converts DeepSeek-style file blocks into ordinary text context.
// Small documents are included in full; large documents contribute only the chunks most related
// to the latest question. The original binary never goes to an OpenAI-compatible provider.
func (a *app) buildOpenAIRequestWithFiles(ctx context.Context, in chatRequest, cfg llmConfig) (openAIRequest, string, error) {
	lastUser := ""
	for _, message := range in.Messages {
		if message.Role == "user" {
			if text := textContent(message.Content); text != "" {
				lastUser = text
			}
		}
	}
	messages := make([]openAIMessage, 0, len(in.Messages))
	for _, message := range in.Messages {
		if message.Role != "user" && message.Role != "assistant" {
			continue
		}
		content, err := a.contentWithLocalFiles(ctx, message.Content, lastUser)
		if err != nil {
			return openAIRequest{}, "", err
		}
		if content == "" {
			continue
		}
		messages = append(messages, openAIMessage{Role: message.Role, Content: content})
	}
	if len(messages) == 0 {
		return openAIRequest{}, "", errors.New("no user or assistant text")
	}
	return openAIRequest{Model: cfg.Model, Messages: messages, Temperature: cfg.Temperature, Stream: true, StreamOptions: map[string]bool{"include_usage": true}}, lastUser, nil
}

func (a *app) contentWithLocalFiles(ctx context.Context, value any, query string) (string, error) {
	text := textContent(value)
	ids := fileIDs(value)
	if len(ids) == 0 {
		return text, nil
	}
	var b strings.Builder
	for _, id := range ids {
		var item storedFile
		err := a.db.QueryRowContext(ctx, `SELECT id,profile_id,storage_kind,filename,mime_type,size_bytes,COALESCE(extracted_text,'') FROM uploaded_files WHERE id=?`, id).Scan(&item.ID, &item.ProfileID, &item.StorageKind, &item.Filename, &item.MIMEType, &item.SizeBytes, &item.ExtractedText)
		if err != nil || item.StorageKind != "local" || item.ExtractedText == "" {
			return "", fmt.Errorf("file_ids do not exist or are not created under your account: %s", id)
		}
		selected := selectDocumentText(item.ExtractedText, query)
		fmt.Fprintf(&b, "[附件：%s]\n%s\n[附件结束]\n", item.Filename, selected)
	}
	if text != "" {
		b.WriteString(text)
	}
	return strings.TrimSpace(b.String()), nil
}

func fileIDs(value any) []string {
	parts, ok := value.([]any)
	if !ok {
		return nil
	}
	var ids []string
	for _, part := range parts {
		m, ok := part.(map[string]any)
		if !ok {
			continue
		}
		typeName, _ := m["type"].(string)
		if typeName != "document" && typeName != "image" {
			continue
		}
		source, _ := m["source"].(map[string]any)
		id, _ := source["file_id"].(string)
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func referenceOpeningRequested(in chatRequest) (int, []string, bool) {
	for index := len(in.Messages) - 1; index >= 0; index-- {
		message := in.Messages[index]
		if message.Role != "user" {
			continue
		}
		ids := fileIDs(message.Content)
		return index, ids, strings.Contains(textContent(message.Content), referenceOpening) && len(ids) > 0
	}
	return -1, nil, false
}

func firstDocumentLines(text string, limit int) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) > limit {
		lines = lines[:limit]
	}
	return strings.Join(lines, "\n")
}

func referenceOpeningPrompt(files []storedFile) (string, error) {
	var b strings.Builder
	for _, item := range files {
		text := firstDocumentLines(item.ExtractedText, 20)
		if strings.TrimSpace(text) == "" {
			return "", fmt.Errorf("attachment has no readable text: %s", item.Filename)
		}
		b.WriteString(referenceDivider)
		b.WriteByte('\n')
		b.WriteString(filepath.Base(item.Filename))
		b.WriteByte('\n')
		b.WriteString(text)
		b.WriteByte('\n')
	}
	b.WriteString(referenceDivider)
	return b.String(), nil
}

func (a *app) rewriteReferenceOpening(ctx context.Context, in chatRequest, cfg llmConfig) (chatRequest, bool, error) {
	index, ids, requested := referenceOpeningRequested(in)
	if !requested {
		return in, false, nil
	}
	files := make([]storedFile, 0, len(ids))
	for _, id := range ids {
		var item storedFile
		err := a.db.QueryRowContext(ctx, `SELECT id,profile_id,storage_kind,filename,mime_type,size_bytes,COALESCE(extracted_text,'') FROM uploaded_files WHERE id=? AND profile_id=? AND storage_kind='deepseek'`, id, cfg.ProfileID).Scan(&item.ID, &item.ProfileID, &item.StorageKind, &item.Filename, &item.MIMEType, &item.SizeBytes, &item.ExtractedText)
		if err != nil {
			return in, true, fmt.Errorf("attachment is unavailable: %s", id)
		}
		files = append(files, item)
	}
	prompt, err := referenceOpeningPrompt(files)
	if err != nil {
		return in, true, err
	}
	messages := append([]appMessage(nil), in.Messages...)
	messages[index].Content = prompt
	in.Messages = messages
	return in, true, nil
}

func selectDocumentText(text, query string) string {
	runes := []rune(text)
	if len(runes) <= fullDocumentRunes {
		return text
	}
	terms := queryTerms(query)
	type ranked struct{ index, score int }
	var chunks []ranked
	for start, index := 0, 0; start < len(runes); start, index = start+chunkRunes, index+1 {
		end := min(start+chunkRunes, len(runes))
		lower := strings.ToLower(string(runes[start:end]))
		score := 0
		for _, term := range terms {
			score += strings.Count(lower, term) * (2 + len([]rune(term)))
		}
		chunks = append(chunks, ranked{index: index, score: score})
	}
	sort.SliceStable(chunks, func(i, j int) bool {
		if chunks[i].score == chunks[j].score {
			return chunks[i].index < chunks[j].index
		}
		return chunks[i].score > chunks[j].score
	})
	limit := maxRetrievedRunes / chunkRunes
	if len(chunks) > limit {
		chunks = chunks[:limit]
	}
	sort.Slice(chunks, func(i, j int) bool { return chunks[i].index < chunks[j].index })
	var b strings.Builder
	for _, chunk := range chunks {
		start := chunk.index * chunkRunes
		end := min(start+chunkRunes, len(runes))
		fmt.Fprintf(&b, "\n--- 相关片段 %d ---\n%s", chunk.index+1, string(runes[start:end]))
	}
	return strings.TrimSpace(b.String())
}

func queryTerms(query string) []string {
	lower := strings.ToLower(query)
	words := strings.FieldsFunc(lower, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) })
	seen := map[string]bool{}
	terms := make([]string, 0, len(words)+32)
	for _, word := range words {
		if len([]rune(word)) >= 2 && !seen[word] {
			seen[word] = true
			terms = append(terms, word)
		}
	}
	r := []rune(lower)
	for i := 0; i+1 < len(r); i++ {
		if unicode.Is(unicode.Han, r[i]) && unicode.Is(unicode.Han, r[i+1]) {
			term := string(r[i : i+2])
			if !seen[term] {
				seen[term] = true
				terms = append(terms, term)
			}
		}
	}
	return terms
}

var textExtensions = map[string]bool{
	"txt": true, "md": true, "markdown": true, "csv": true, "tsv": true, "json": true, "jsonl": true, "xml": true,
	"html": true, "htm": true, "log": true, "yaml": true, "yml": true, "ini": true, "conf": true, "sql": true,
	"go": true, "c": true, "h": true, "cc": true, "cpp": true, "cxx": true, "hpp": true, "cs": true, "java": true,
	"js": true, "jsx": true, "ts": true, "tsx": true, "css": true, "scss": true, "py": true, "php": true, "rb": true,
	"rs": true, "sh": true, "zsh": true, "fish": true, "swift": true, "kt": true, "kts": true, "vue": true, "svelte": true,
}

func extractDocument(name string, data []byte) (string, error) {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
	if textExtensions[ext] {
		return decodeText(data)
	}
	switch ext {
	case "pdf":
		return extractPDF(data)
	case "docx":
		return extractOfficeText(data, "word/document.xml")
	case "pptx":
		return extractOfficePrefix(data, "ppt/slides/slide")
	case "xlsx":
		return extractXLSX(data)
	default:
		return "", errors.New("unsupported file type")
	}
}

func extractPDF(data []byte) (string, error) {
	file, err := os.CreateTemp("", "ds-api-demo-*.pdf")
	if err != nil {
		return "", err
	}
	name := file.Name()
	defer os.Remove(name)
	if _, err = file.Write(data); err != nil {
		file.Close()
		return "", err
	}
	if err = file.Close(); err != nil {
		return "", err
	}
	opened, reader, err := pdf.Open(name)
	if err != nil {
		return "", err
	}
	defer opened.Close()
	plain, err := reader.GetPlainText()
	if err != nil {
		return "", err
	}
	text, err := io.ReadAll(io.LimitReader(plain, maxUploadBytes))
	if err != nil || strings.TrimSpace(string(text)) == "" {
		return "", errors.New("no readable PDF text")
	}
	return string(text), nil
}

type xlsxCell struct {
	Reference string `xml:"r,attr"`
	Type      string `xml:"t,attr"`
	Value     string `xml:"v"`
	Inline    string `xml:"is>t"`
}

type xlsxRow struct {
	Cells []xlsxCell `xml:"c"`
}

type xlsxSheet struct {
	Rows []xlsxRow `xml:"sheetData>row"`
}

func extractXLSX(data []byte) (string, error) {
	reader, err := openOfficeZip(data)
	if err != nil {
		return "", err
	}
	var shared []string
	var sheets []*zip.File
	for _, file := range reader.File {
		switch {
		case file.Name == "xl/sharedStrings.xml":
			shared, err = readSharedStrings(file)
			if err != nil {
				return "", err
			}
		case strings.HasPrefix(file.Name, "xl/worksheets/sheet") && strings.HasSuffix(file.Name, ".xml"):
			sheets = append(sheets, file)
		}
	}
	sort.Slice(sheets, func(i, j int) bool { return sheets[i].Name < sheets[j].Name })
	var out strings.Builder
	for _, file := range sheets {
		r, err := file.Open()
		if err != nil {
			return "", err
		}
		var sheet xlsxSheet
		err = xml.NewDecoder(io.LimitReader(r, 64<<20)).Decode(&sheet)
		r.Close()
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&out, "\n[%s]\n", filepath.Base(file.Name))
		for _, row := range sheet.Rows {
			values := make([]string, 0, len(row.Cells))
			for _, cell := range row.Cells {
				value := cell.Value
				if cell.Type == "s" {
					if index, parseErr := strconv.Atoi(strings.TrimSpace(value)); parseErr == nil && index >= 0 && index < len(shared) {
						value = shared[index]
					}
				} else if cell.Type == "inlineStr" {
					value = cell.Inline
				}
				values = append(values, value)
			}
			out.WriteString(strings.Join(values, "\t"))
			out.WriteByte('\n')
		}
	}
	if strings.TrimSpace(out.String()) == "" {
		return "", errors.New("no readable spreadsheet data")
	}
	return strings.TrimSpace(out.String()), nil
}

func readSharedStrings(file *zip.File) ([]string, error) {
	r, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	decoder := xml.NewDecoder(io.LimitReader(r, 64<<20))
	var values []string
	var current strings.Builder
	inItem := false
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch node := token.(type) {
		case xml.StartElement:
			if node.Name.Local == "si" {
				inItem = true
				current.Reset()
			} else if inItem && node.Name.Local == "t" {
				var text string
				if err := decoder.DecodeElement(&text, &node); err != nil {
					return nil, err
				}
				current.WriteString(text)
			}
		case xml.EndElement:
			if node.Name.Local == "si" && inItem {
				values = append(values, current.String())
				inItem = false
			}
		}
	}
	return values, nil
}

func decodeText(data []byte) (string, error) {
	if bytes.HasPrefix(data, []byte{0xef, 0xbb, 0xbf}) {
		data = data[3:]
	}
	if utf8.Valid(data) && !bytes.Contains(data, []byte{0}) {
		return string(data), nil
	}
	if len(data) >= 2 && (bytes.HasPrefix(data, []byte{0xff, 0xfe}) || bytes.HasPrefix(data, []byte{0xfe, 0xff})) {
		little := data[0] == 0xff
		units := make([]uint16, 0, (len(data)-2)/2)
		for i := 2; i+1 < len(data); i += 2 {
			if little {
				units = append(units, uint16(data[i])|uint16(data[i+1])<<8)
			} else {
				units = append(units, uint16(data[i])<<8|uint16(data[i+1]))
			}
		}
		return string(utf16.Decode(units)), nil
	}
	return "", errors.New("text is not UTF-8 or UTF-16")
}

func extractOfficeText(data []byte, exactName string) (string, error) {
	reader, err := openOfficeZip(data)
	if err != nil {
		return "", err
	}
	for _, file := range reader.File {
		if file.Name == exactName {
			return extractXMLValues(file)
		}
	}
	return "", errors.New("document XML not found")
}

func extractOfficePrefix(data []byte, prefix string) (string, error) {
	reader, err := openOfficeZip(data)
	if err != nil {
		return "", err
	}
	files := make([]*zip.File, 0)
	for _, file := range reader.File {
		if strings.HasPrefix(file.Name, prefix) && strings.HasSuffix(file.Name, ".xml") {
			files = append(files, file)
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	var b strings.Builder
	for _, file := range files {
		value, err := extractXMLValues(file)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(value) != "" {
			fmt.Fprintf(&b, "\n[%s]\n%s", filepath.Base(file.Name), value)
		}
	}
	if b.Len() == 0 {
		return "", errors.New("no readable document text")
	}
	return strings.TrimSpace(b.String()), nil
}

func openOfficeZip(data []byte) (*zip.Reader, error) {
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	var expanded uint64
	for _, file := range reader.File {
		if file.UncompressedSize64 > maxUploadBytes {
			return nil, errors.New("document entry is too large")
		}
		expanded += file.UncompressedSize64
		if expanded > maxExpandedBytes {
			return nil, errors.New("expanded document is too large")
		}
	}
	return reader, nil
}

func extractXMLValues(file *zip.File) (string, error) {
	r, err := file.Open()
	if err != nil {
		return "", err
	}
	defer r.Close()
	decoder := xml.NewDecoder(io.LimitReader(r, 64<<20))
	var b strings.Builder
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		start, ok := token.(xml.StartElement)
		if !ok || (start.Name.Local != "t" && start.Name.Local != "v") {
			continue
		}
		var value string
		if decoder.DecodeElement(&value, &start) == nil && value != "" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(value)
		}
	}
	return b.String(), nil
}
