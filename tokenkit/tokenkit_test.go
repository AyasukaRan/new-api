package tokenkit

import (
	"math/rand"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tiktoken-go/tokenizer/codec"
)

func TestModelFamily(t *testing.T) {
	for _, tc := range []struct {
		model  string
		family Family
	}{
		{"claude-3-5-sonnet-20240620", FamilyClaude},
		{"claude-sonnet-4-20250514", FamilyClaude},
		{"claude-sonnet-4-5-20250929", FamilyClaude},
		{"claude-haiku-4-5", FamilyClaude},
		{"claude-sonnet-4-6", FamilyClaude},
		// Claude Opus 4.7 introduced the tokenizer every later Claude model uses.
		{"claude-opus-4-7", FamilyClaude47},
		{"claude-opus-4-7@20260416", FamilyClaude47},
		{"us.anthropic.claude-opus-4-7-v1:0", FamilyClaude47},
		{"claude-sonnet-5", FamilyClaude47},
		{"claude-fable-5-1", FamilyClaude47},
		{"Claude-Opus-5-5", FamilyClaude47},
		{"claude-mythos-preview", FamilyClaude47},
		{"gemini-3.7-flash", FamilyGemini},
		{"gpt-5.6-sol", FamilyOpenAI},
		{"gpt-6-astra", FamilyOpenAI},
		{"o3-mini", FamilyOpenAI},
		{"deepseek-v4", FamilyUnknown},
	} {
		assert.Equal(t, tc.family, ModelFamily(tc.model), tc.model)
	}
}

func TestEstimateUsesFamilyWeights(t *testing.T) {
	const text = "func main() {\n\tfmt.Println(\"统计 token\", 42)\n}\nSee https://example.com/a?b=1"
	require.NotEqual(t, EstimateFamily(FamilyClaude, text), EstimateFamily(FamilyClaude47, text))

	assert.Equal(t, EstimateFamily(FamilyClaude, text), Estimate("claude-haiku-4-5", text))
	assert.Equal(t, EstimateFamily(FamilyClaude47, text), Estimate("claude-sonnet-5", text))
	assert.Equal(t, EstimateFamily(FamilyUnknown, text), Estimate("deepseek-v4", text))
	assert.Equal(t, EstimateFamily(FamilyUnknown, text), EstimateFamily("other", text))
	assert.Zero(t, Estimate("claude-sonnet-5", ""))
}

func TestCountUsesTiktokenForOpenAIModels(t *testing.T) {
	const text = "大语言模型按 token 计费；Large language models bill by token. 🙂"
	o200k, _ := codec.NewO200kBase().Count(text)
	cl100k, _ := codec.NewCl100kBase().Count(text)
	require.NotEqual(t, o200k, cl100k)

	assert.Equal(t, o200k, Count("gpt-5.6-sol", text))
	assert.Equal(t, o200k, Count("gpt-6-astra", text))
	assert.Equal(t, o200k, Count("gpt-4o-mini", text))
	assert.Equal(t, cl100k, Count("gpt-4", text))
	assert.Equal(t, cl100k, Count("gpt-3.5-turbo", text))
	assert.Equal(t, Estimate("claude-sonnet-5", text), Count("claude-sonnet-5", text))
}

// Long runs without separators are cut before encoding so BPE stays linear;
// ordinary text is counted exactly and cut runs stay within 0.5%.
func TestCountCutsOnlyLongRuns(t *testing.T) {
	encoder := codec.NewO200kBase()
	ordinary := strings.Repeat("func main() {\n\tfmt.Println(\"统计 token，按模型计费。\", 42)\n}\n| a | b |\n|---|---|\n", 200)
	want, _ := encoder.Count(ordinary)
	assert.Equal(t, want, Count("gpt-5.6-sol", ordinary))

	rng := rand.New(rand.NewSource(1))
	var cjk strings.Builder
	for range 5000 {
		cjk.WriteRune(rune(0x4E00 + rng.Intn(0x9FA5-0x4E00)))
	}
	for _, text := range []string{cjk.String(), strings.Repeat("token", 2000), "a" + strings.Repeat(" ", 10000) + "b", strings.Repeat("=", 10000)} {
		exact, _ := encoder.Count(text)
		assert.InEpsilon(t, exact, Count("gpt-5.6-sol", text), 0.005)
	}
}

// Expected counts were generated offline by Python tokenizers 0.22.2 using
// DeepSeek-V4.1-Flash tokenizer c90dfa01249db1be4245780a052ede752e1361c612ac6d08e2bdada7d599476b.
func TestCountDeepSeekPublishedTokenizer(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       int
	}{
		{name: "empty", text: "", want: 0},
		{name: "english", text: "The quick brown fox jumps over the lazy dog. 1234567890", want: 15},
		{name: "cjk", text: "你好，世界！这是深度求索分词测试。繁體中文測試。", want: 15},
		{name: "code", text: "def fib(n):\n    return n if n < 2 else fib(n-1) + fib(n-2)\n", want: 24},
		{name: "json", text: "{\"name\":\"张三\",\"items\":[0,false,null],\"emoji\":\"😀\"}", want: 18},
		{name: "emoji", text: "😀👍🏽👩‍💻🏳️‍🌈🇨🇳", want: 19},
		{name: "korean", text: "안녕하세요 세계입니다. DeepSeek 토큰 테스트.", want: 17},
		{name: "combining", text: "é é Å Å ñ ñ", want: 10},
		{name: "whitespace", text: " \t\n\r\n      　", want: 8},
		{name: "special_literal", text: "<｜begin▁of▁sentence｜><｜User｜>Hello<｜Assistant｜><think>reason</think><｜end▁of▁sentence｜>", want: 8},
		{name: "variant_specials", text: "<｜System｜><image><｜deepseek_image｜><table></table><td></td><tr></tr><｜image｜>", want: 21},
		{name: "long_ascii_run", text: strings.Repeat("a", 4096), want: 512},
		{name: "long_cjk_run", text: strings.Repeat("测试", 2048), want: 2048},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count, err := CountDeepSeek(tc.text)
			require.NoError(t, err)
			assert.Equal(t, tc.want, count)
		})
	}
	_, err := CountDeepSeek(string([]byte{0x80, 0x80}))
	require.Error(t, err)
	_, err = CountDeepSeek(strings.Repeat("x", (32<<20)+1))
	require.Error(t, err)
	_, err = CountDeepSeek(strings.Repeat("a", (64<<10)+1))
	require.Error(t, err)
}
