package aiops

import (
	"encoding/json"
)

const knowledgeHistoryNotice = "[历史知识正文含凭据，展示记录已脱敏，不能作为完整安装脚本执行；请由管理员先核对并清理原文。]"

func knowledgeCallSecrets(calls []ToolCall) []string {
	var out []string
	for _, call := range calls {
		if !oneOf(call.Function.Name, "knowledge_create", "knowledge_save") {
			continue
		}
		var args map[string]any
		if json.Unmarshal([]byte(call.Function.Arguments), &args) != nil {
			continue
		}
		for _, value := range args {
			if text, ok := value.(string); ok {
				out = append(out, knowledgeTextSecrets(text)...)
			}
		}
	}
	return out
}

func knowledgeResultSecrets(content string) []string {
	var result struct {
		Content string `json:"content"`
	}
	if json.Unmarshal([]byte(content), &result) != nil {
		return nil
	}
	return knowledgeTextSecrets(result.Content)
}

// Replace values after decoding JSON so quotes/backslashes inside credentials
// cannot break persisted tool-call arguments or tool results.
func redactKnowledgeJSON(value any, secrets []string) any {
	switch item := value.(type) {
	case string:
		return redactKnowledgeText(redactSSHOutput(item, secrets, true))
	case map[string]any:
		for key, child := range item {
			item[key] = redactKnowledgeJSON(child, secrets)
		}
	case []any:
		for index, child := range item {
			item[index] = redactKnowledgeJSON(child, secrets)
		}
	}
	return value
}

// This is a persistence-only copy. The original tool messages must continue to
// the current model request with their usable script contents intact. Later
// turns receive the explicit notice rather than a misleading partial script.
func redactKnowledgeMessages(messages []providerMessage, knownSecrets []string) []providerMessage {
	secrets := append([]string(nil), knownSecrets...)
	getIDs := map[string]bool{}
	for _, message := range messages {
		secrets = append(secrets, knowledgeCallSecrets(message.ToolCalls)...)
		for _, call := range message.ToolCalls {
			if call.Function.Name == "knowledge_get" {
				getIDs[call.ID] = true
			}
		}
	}
	for _, message := range messages {
		if message.Role == "tool" && getIDs[message.ToolCallID] {
			secrets = append(secrets, knowledgeResultSecrets(message.Content)...)
		}
	}
	out := append([]providerMessage(nil), messages...)
	for i := range out {
		message := &out[i]
		message.ToolCalls = append([]ToolCall(nil), message.ToolCalls...)
		for j := range message.ToolCalls {
			call := &message.ToolCalls[j]
			var args map[string]any
			if json.Unmarshal([]byte(call.Function.Arguments), &args) != nil {
				continue
			}
			originalBody, _ := args["content"].(string)
			redactKnowledgeJSON(args, secrets)
			redactedBody, _ := args["content"].(string)
			if oneOf(call.Function.Name, "knowledge_create", "knowledge_save") && redactedBody != originalBody {
				message.Content += "\n" + knowledgeHistoryNotice
			}
			raw, _ := json.Marshal(args)
			call.Function.Arguments = string(raw)
		}
		if message.Role == "tool" {
			var result map[string]any
			if json.Unmarshal([]byte(message.Content), &result) == nil {
				body, _ := result["content"].(string)
				protected, _ := result["contains_credentials"].(bool)
				if getIDs[message.ToolCallID] && (protected || knowledgeContentHasCredentials(body)) {
					// A page may start in the middle of a credential; redact the
					// whole body rather than relying on a complete assignment.
					result["content"] = knowledgeHistoryNotice
					result["content_redacted"] = true
				}
				redactKnowledgeJSON(result, secrets)
				raw, _ := json.Marshal(result)
				message.Content = string(raw)
				continue
			}
		}
		message.Content = redactKnowledgeText(redactSSHOutput(message.Content, secrets, true))
	}
	return out
}
