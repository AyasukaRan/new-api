package service

import (
	"net/http"
	"regexp"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/tidwall/gjson"
)

const requestSourcePromptMaxBytes = 64 * 1024
const requestSourcePromptMaxItems = 64

// These explicit product introductions are display hints, not authenticated
// client identities. A generic Codex prompt cannot identify its UI variant.
// Sources: openai/codex codex-rs/prompts/templates/realtime/backend_prompt.md;
// anomalyco/opencode packages/opencode/src/session/prompt/meta.txt;
// Claude Code's client-supplied CLI introduction; cline/cline discussion #8377.
var requestSourcePromptSignatures = []struct {
	name, example string
	pattern       *regexp.Regexp
}{
	{"Claude Code", "You are Claude Code, Anthropic's official CLI for Claude.", regexp.MustCompile(`(?i)^\s*You are Claude Code, Anthropic['’]s official CLI for Claude\.`)},
	{"Codex", "You are Codex, an agent based on GPT-6.", regexp.MustCompile(`(?i)^\s*(?:#[^\n]{0,120}\r?\n\s*)?You are Codex, (?:an agent based on |a coding agent(?: based on |\b)|an OpenAI general-purpose agentic assistant\b)`)},
	{"OpenCode", "You are OpenCode, a coding agent.", regexp.MustCompile(`(?i)^\s*You are OpenCode, a coding agent\b`)},
	{"Cline", "You are Cline, a highly skilled software engineer.", regexp.MustCompile(`(?i)^\s*You are Cline, (?:a highly skilled software engineer|an expert software engineer)\b`)},
}

type requestClientIdentity struct {
	name, source, header string
}

// classifyRequestClient runs once before adaptor conversion and stores labels
// only. Custom rules remain first-match; builtin prompt hints supplement generic
// transports and never replace explicit desktop/extension/CLI declarations.
func classifyRequestClient(header http.Header, request dto.Request) requestClientIdentity {
	identity := requestClientIdentity{header: IdentifyRequestClient(header), source: "headers"}
	identity.name = identity.header
	prompts := requestSourceSystemPrompts(request)
	if name, source := operation_setting.MatchConfiguredRequestSource(header, prompts); name != "" {
		identity.name, identity.source = name, source
		return identity
	}
	builtin := identifyBuiltinRequestClient(header)
	if !requestSourceAllowsPrompt(builtin) {
		return identity
	}
	matched := ""
	for _, signature := range requestSourcePromptSignatures {
		for _, prompt := range prompts {
			if !signature.pattern.MatchString(prompt) {
				continue
			}
			if matched != "" && matched != signature.name {
				return identity // Conflicting product introductions are ambiguous.
			}
			matched = signature.name
			break
		}
	}
	if matched == "" {
		return identity
	}
	setting := operation_setting.BuiltinRequestSourceSettingFor(matched)
	if !setting.Enabled {
		return identity
	}
	identity.name, identity.source = matched, "system_prompt"
	if setting.DisplayName != "" {
		identity.name = setting.DisplayName
	}
	return identity
}

func requestSourceAllowsPrompt(source string) bool {
	switch source {
	case "", "Normal HTTP", "Sub2-API", "LangChain", "Vercel AI SDK", "OpenAI .NET SDK", "JavaScript client", "Chromium browser":
		return true
	}
	for _, names := range []map[string]string{requestSourceSDKs, requestSourceHTTPClients, requestSourceRuntimes, requestSourceLanguages} {
		for _, name := range names {
			if name == source {
				return true
			}
		}
	}
	return false
}

type requestSourcePromptCollector struct {
	texts   []string
	bytes   int
	invalid bool
}

func (p *requestSourcePromptCollector) add(text string) {
	if text == "" || p.invalid {
		return
	}
	if len(p.texts) >= requestSourcePromptMaxItems || len(text) > requestSourcePromptMaxBytes-p.bytes || !utf8.ValidString(text) {
		p.invalid = true
		return
	}
	p.texts = append(p.texts, text)
	p.bytes += len(text)
}

// content only reads textual blocks already decoded by the protocol DTO. It
// never marshals arbitrary content, follows media URLs, or inspects tool data.
func (p *requestSourcePromptCollector) content(content any) {
	switch value := content.(type) {
	case string:
		p.add(value)
	case []any:
		for _, part := range value[:min(len(value), requestSourcePromptMaxItems)] {
			block, ok := part.(map[string]any)
			if !ok || block["type"] != "text" && block["type"] != "input_text" {
				continue
			}
			text, _ := block["text"].(string)
			p.add(text)
		}
	case []dto.MediaContent:
		for _, part := range value[:min(len(value), requestSourcePromptMaxItems)] {
			if part.Type == "text" || part.Type == "input_text" {
				p.add(part.Text)
			}
		}
	case []dto.ClaudeMediaMessage:
		for _, part := range value[:min(len(value), requestSourcePromptMaxItems)] {
			if part.Type == "text" && part.Text != nil {
				p.add(*part.Text)
			}
		}
	}
}

func (p *requestSourcePromptCollector) jsonContent(value gjson.Result) {
	if value.Type == gjson.String {
		p.add(value.Str)
		return
	}
	if !value.IsArray() {
		return
	}
	count := 0
	value.ForEach(func(_, part gjson.Result) bool {
		count++
		if count > requestSourcePromptMaxItems || p.invalid {
			return false
		}
		kind := part.Get("type").String()
		if kind == "text" || kind == "input_text" {
			text := part.Get("text")
			if text.Type == gjson.String {
				p.add(text.Str)
			}
		}
		return true
	})
}

// Responses keeps Input as raw JSON. Bound the byte scan before parsing and
// accept only complete leading items: a large user history after a complete
// developer message must not erase that message's source hint.
func (p *requestSourcePromptCollector) responses(instructions, input common.RawMessage) {
	if len(instructions) > requestSourcePromptMaxBytes {
		p.invalid = true
		return
	}
	if len(instructions) > 0 {
		p.jsonContent(gjson.ParseBytes(instructions))
	}
	prefix := input[:min(len(input), requestSourcePromptMaxBytes)]
	value := gjson.ParseBytes(prefix)
	if !value.IsArray() {
		return
	}
	count := 0
	value.ForEach(func(_, item gjson.Result) bool {
		count++
		if count > requestSourcePromptMaxItems || p.invalid {
			return false
		}
		role := item.Get("role").String()
		if !gjson.Valid(item.Raw) {
			if role == "system" || role == "developer" {
				p.invalid = true
			}
			return false
		}
		kind := item.Get("type").String()
		if (kind == "" || kind == "message") && (role == "system" || role == "developer") {
			p.jsonContent(item.Get("content"))
		}
		return true
	})
}

func requestSourceSystemPrompts(request dto.Request) []string {
	var prompts requestSourcePromptCollector
	switch request := request.(type) {
	case *dto.GeneralOpenAIRequest:
		if request != nil {
			for _, message := range request.Messages[:min(len(request.Messages), requestSourcePromptMaxItems)] {
				if message.Role == "system" || message.Role == "developer" {
					prompts.content(message.Content)
				}
			}
		}
	case *dto.ClaudeRequest:
		if request != nil {
			prompts.content(request.System)
		}
	case *dto.OpenAIResponsesRequest:
		if request != nil {
			prompts.responses(request.Instructions, request.Input)
		}
	case *dto.OpenAIResponsesCompactionRequest:
		if request != nil {
			prompts.responses(request.Instructions, request.Input)
		}
	case *dto.GeminiChatRequest:
		if request != nil && request.SystemInstructions != nil {
			parts := request.SystemInstructions.Parts
			for _, part := range parts[:min(len(parts), requestSourcePromptMaxItems)] {
				if !part.Thought {
					prompts.add(part.Text)
				}
			}
		}
	}
	if prompts.invalid {
		return nil
	}
	return prompts.texts
}
