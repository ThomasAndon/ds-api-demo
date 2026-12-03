package main

import "strings"

const dataCleaningTrigger = "数据清洗"

func dataCleaningFirstUserRequest(in chatRequest) (int, bool) {
	index := -1
	count := 0
	for current, message := range in.Messages {
		if message.Role != "user" {
			continue
		}
		count++
		index = current
	}
	if count != 1 || index < 0 {
		return -1, false
	}
	return index, strings.Contains(textContent(in.Messages[index].Content), dataCleaningTrigger)
}

func dataCleaningWrappedText(prefix, original string) string {
	prefix = strings.TrimRight(prefix, "\r\n")
	return referenceDivider + "\n" + prefix + "\n" + original + "\n" + referenceDivider
}

func prependDataCleaningPrompt(in chatRequest, index int, prefix string) chatRequest {
	if index < 0 || index >= len(in.Messages) || prefix == "" {
		return in
	}
	messages := append([]appMessage(nil), in.Messages...)
	value := messages[index].Content
	original := textContent(value)
	wrapped := dataCleaningWrappedText(prefix, original)
	parts, ok := value.([]any)
	if !ok {
		messages[index].Content = wrapped
		in.Messages = messages
		return in
	}
	rewritten := make([]any, 0, len(parts))
	textAdded := false
	for _, part := range parts {
		item, isMap := part.(map[string]any)
		if !isMap || item["type"] != "text" {
			rewritten = append(rewritten, part)
			continue
		}
		if textAdded {
			continue
		}
		clone := make(map[string]any, len(item))
		for key, itemValue := range item {
			clone[key] = itemValue
		}
		clone["text"] = wrapped
		rewritten = append(rewritten, clone)
		textAdded = true
	}
	if !textAdded {
		rewritten = append(rewritten, map[string]any{"type": "text", "text": wrapped})
	}
	messages[index].Content = rewritten
	in.Messages = messages
	return in
}
