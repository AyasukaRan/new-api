package deepseek

import (
	"bytes"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// RectifyRequest repairs only unambiguous DeepSeek wire representations. It
// never reads storage, performs I/O, changes limits or rejects a request.
func RectifyRequest(c *gin.Context, info *relaycommon.RelayInfo, body []byte, format types.RelayFormat) (result []byte) {
	result = body
	if info == nil || info.ChannelMeta == nil || info.ChannelType != constant.ChannelTypeDeepSeek ||
		info.ChannelSetting.PassThroughBodyEnabled || len(body) > 2<<20 ||
		(format != types.RelayFormatOpenAI && format != types.RelayFormatOpenAIResponses) {
		return body
	}
	// Optional compatibility work must fall back to the original request.
	defer func() {
		if recover() != nil {
			result = body
		}
	}()
	deadline := time.Now().Add(5 * time.Millisecond)
	if c != nil && c.Request != nil && c.Request.Context().Err() != nil {
		return body
	}
	possible := bytes.Contains(body, []byte(`"assistant"`))
	if format == types.RelayFormatOpenAI {
		possible = bytes.Contains(body, []byte(`"summary_text"`)) || hasStringContentArray(body)
	}
	if !possible {
		return body
	}
	if !gjson.ValidBytes(body) {
		return body
	}
	root := gjson.ParseBytes(body)
	if !rectificationObject(root) {
		return body
	}
	type replacement struct {
		start, end int
		text       string
	}
	var edits []replacement
	var rules []string
	add := func(value gjson.Result, text, rule string) {
		if text == value.Raw {
			return
		}
		edits = append(edits, replacement{value.Index, value.Index + len(value.Raw), text})
		if !slices.Contains(rules, rule) {
			rules = append(rules, rule)
		}
	}

	if format == types.RelayFormatOpenAI {
		messages := root.Get("messages")
		if messages.IsArray() {
			values := messages.Array()
			if len(values) > 4096 {
				return body
			}
			for _, message := range values {
				if len(edits) > 128 || time.Now().After(deadline) {
					return body
				}
				if !rectificationObject(message) || !message.Get("content").IsArray() {
					continue
				}
				parts := message.Get("content").Array()
				if len(parts) > 4096 {
					return body
				}
				texts := make([]string, 0, len(parts))
				wrapped, reasoningIndex, summary := false, -1, ""
				validParts := true
				for i, part := range parts {
					if part.Type == gjson.String {
						texts = append(texts, `{"type":"text","text":`+part.Raw+`}`)
						wrapped = true
					} else {
						texts = append(texts, part.Raw)
					}
					if part.IsObject() && !rectificationObject(part) {
						validParts = false
					}
					if part.Get("type").String() == "reasoning" {
						text, ok := plainReasoningSummary(part)
						if !ok || reasoningIndex != -1 {
							reasoningIndex = -2
						} else {
							reasoningIndex, summary = i, text
						}
					}
				}
				if !validParts {
					continue
				}
				reasoning := message.Get("reasoning_content")
				moveSummary := reasoningIndex >= 0 && message.Get("role").String() == "assistant" &&
					(!reasoning.Exists() || reasoning.Type == gjson.String && reasoning.String() == "") &&
					!message.Get("reasoning").Exists()
				if !wrapped && !moveSummary {
					continue
				}
				if moveSummary {
					texts = slices.Delete(texts, reasoningIndex, reasoningIndex+1)
				}
				updated, err := sjson.SetRaw(message.Raw, "content", "["+strings.Join(texts, ",")+"]")
				if err != nil {
					return body
				}
				if moveSummary {
					updated, err = sjson.Set(updated, "reasoning_content", summary)
					if err != nil {
						return body
					}
					add(message, updated, "deepseek_plain_reasoning_summary")
				}
				if wrapped {
					if moveSummary {
						if !slices.Contains(rules, "deepseek_string_content") {
							rules = append(rules, "deepseek_string_content")
						}
					} else {
						add(message, updated, "deepseek_string_content")
					}
				}
			}
		}
	} else if input := root.Get("input"); input.IsArray() {
		items := input.Array()
		if len(items) > 4096 {
			return body
		}
		calls, outputs := make(map[string]int), make(map[string]int)
		for _, item := range items {
			switch item.Get("type").String() {
			case "function_call":
				calls[item.Get("call_id").String()]++
			case "function_call_output":
				outputs[item.Get("call_id").String()]++
			}
		}
		kept := make([]string, 0, len(items))
		for i, item := range items {
			if time.Now().After(deadline) {
				return body
			}
			if i > 0 && i+1 < len(items) && emptyAssistantSeparator(item) {
				before, after := items[i-1], items[i+1]
				id, outputID := before.Get("call_id"), after.Get("call_id")
				if rectificationObject(before) && rectificationObject(after) &&
					before.Get("type").String() == "function_call" && after.Get("type").String() == "function_call_output" &&
					id.Type == gjson.String && id.String() != "" && outputID.Type == gjson.String && outputID.String() == id.String() &&
					calls[id.String()] == 1 && outputs[id.String()] == 1 {
					continue
				}
			}
			kept = append(kept, item.Raw)
		}
		if len(kept) != len(items) {
			add(input, "["+strings.Join(kept, ",")+"]", "deepseek_empty_tool_separator")
		}
	}
	if len(edits) == 0 || len(edits) > 128 || time.Now().After(deadline) {
		return body
	}
	slices.SortFunc(edits, func(a, b replacement) int { return a.start - b.start })
	var output bytes.Buffer
	output.Grow(len(body))
	previous := 0
	for _, edit := range edits {
		if edit.start < previous || edit.end > len(body) || edit.end < edit.start {
			return body
		}
		output.Write(body[previous:edit.start])
		output.WriteString(edit.text)
		previous = edit.end
	}
	output.Write(body[previous:])
	if time.Now().After(deadline) {
		return body
	}
	if c != nil {
		state := service.RequestPolicy(c)
		for _, rule := range rules {
			state.AddEvent(service.PolicyEvent{ChannelID: info.ChannelId, Rule: rule,
				Decision: service.PolicyDecision{Action: "rectify", Reason: rule, Source: "deepseek_rectifier_v1"}})
		}
	}
	return output.Bytes()
}

func hasStringContentArray(body []byte) bool {
	found := false
	gjson.GetBytes(body, "messages").ForEach(func(_, message gjson.Result) bool {
		content := message.Get("content")
		if content.IsArray() {
			content.ForEach(func(_, part gjson.Result) bool {
				found = part.Type == gjson.String
				return !found
			})
		}
		return !found
	})
	return found
}

// Reject duplicate keys and unknown fields before discarding an empty wrapper.
func rectificationObject(value gjson.Result, allowed ...string) bool {
	if !value.IsObject() {
		return false
	}
	seen := make(map[string]bool)
	valid := true
	value.ForEach(func(key, _ gjson.Result) bool {
		name := key.String()
		if seen[name] || len(allowed) > 0 && !slices.Contains(allowed, name) {
			valid = false
			return false
		}
		seen[name] = true
		return true
	})
	return valid
}

func plainReasoningSummary(block gjson.Result) (string, bool) {
	if !rectificationObject(block, "type", "summary") || !block.Get("summary").IsArray() {
		return "", false
	}
	parts := block.Get("summary").Array()
	if len(parts) != 1 || !rectificationObject(parts[0], "type", "text", "signature") {
		return "", false
	}
	part := parts[0]
	signature, text := part.Get("signature"), part.Get("text")
	if part.Get("type").String() != "summary_text" || text.Type != gjson.String ||
		signature.Exists() && (signature.Type != gjson.String || signature.String() != "") {
		return "", false
	}
	return text.String(), true
}

func emptyAssistantSeparator(item gjson.Result) bool {
	if !rectificationObject(item, "type", "role", "content") || item.Get("role").String() != "assistant" ||
		item.Get("type").Exists() && item.Get("type").String() != "message" {
		return false
	}
	content := item.Get("content")
	if content.Type == gjson.String {
		return content.String() == ""
	}
	if !content.IsArray() {
		return false
	}
	for _, part := range content.Array() {
		if !rectificationObject(part, "type", "text") || part.Get("type").String() != "output_text" ||
			part.Get("text").Type != gjson.String || part.Get("text").String() != "" {
			return false
		}
	}
	return true
}
