package tokenkit

import (
	"bytes"
	"compress/gzip"
	"container/heap"
	_ "embed"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dlclark/regexp2/v2"
)

// https://huggingface.co/deepseek-ai/DeepSeek-V4.1-Flash, commit
// 314113f8a7dadb388215396ba5fbee2c610a04d6; see deepseek_tokenizer.LICENSE.
// Pinned locally: cancellation settlement must never download a vocabulary.
//
//go:embed deepseek_tokenizer.json.gz
var deepSeekVocabulary []byte

type deepSeekPair struct{ left, right int }
type deepSeekMerge struct{ rank, id int }
type deepSeekEncoder struct {
	bytes         [256]int
	merges        map[deepSeekPair]deepSeekMerge
	special       map[string]bool
	specialStarts [256]bool
	maxSpecial    int
	splits        []*regexp2.Regexp
}

var deepSeekTokenizer = sync.OnceValues(func() (*deepSeekEncoder, error) {
	reader, err := gzip.NewReader(bytes.NewReader(deepSeekVocabulary))
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	var spec struct {
		Added []struct {
			Content string `json:"content"`
		} `json:"added_tokens"`
		Pre struct {
			Tokenizers []struct {
				Pattern struct {
					Regex string `json:"Regex"`
				} `json:"pattern"`
			} `json:"pretokenizers"`
		} `json:"pre_tokenizer"`
		Model struct {
			Vocab  map[string]int `json:"vocab"`
			Merges []string       `json:"merges"`
		} `json:"model"`
	}
	if err := json.NewDecoder(reader).Decode(&spec); err != nil {
		return nil, err
	}
	encoder := &deepSeekEncoder{merges: make(map[deepSeekPair]deepSeekMerge, len(spec.Model.Merges)), special: make(map[string]bool, len(spec.Added))}
	// ByteLevel maps otherwise non-printable bytes above U+0100.
	extra := 0
	for b := range 256 {
		r := rune(b)
		if !(b >= 33 && b <= 126 || b >= 161 && b <= 172 || b >= 174) {
			r = rune(256 + extra)
			extra++
		}
		id, ok := spec.Model.Vocab[string(r)]
		if !ok {
			return nil, errors.New("DeepSeek tokenizer is missing a byte token")
		}
		encoder.bytes[b] = id
	}
	for rank, pair := range spec.Model.Merges {
		left, right, ok := strings.Cut(pair, " ")
		l, lok := spec.Model.Vocab[left]
		r, rok := spec.Model.Vocab[right]
		id, iok := spec.Model.Vocab[left+right]
		if !ok || !lok || !rok || !iok {
			return nil, errors.New("invalid DeepSeek tokenizer merge")
		}
		encoder.merges[deepSeekPair{l, r}] = deepSeekMerge{rank, id}
	}
	for _, item := range spec.Added {
		if item.Content == "" {
			continue
		}
		encoder.special[item.Content] = true
		encoder.specialStarts[item.Content[0]] = true
		encoder.maxSpecial = max(encoder.maxSpecial, len(item.Content))
	}
	for _, item := range spec.Pre.Tokenizers {
		if item.Pattern.Regex == "" {
			continue
		}
		re, err := regexp2.Compile(item.Pattern.Regex, regexp2.None)
		if err != nil {
			return nil, err
		}
		re.MatchTimeout = time.Second
		encoder.splits = append(encoder.splits, re)
	}
	if len(encoder.splits) != 3 {
		return nil, errors.New("unsupported DeepSeek tokenizer splitting rules")
	}
	return encoder, nil
})

// CountDeepSeek counts received text with DeepSeek's published offline
// vocabulary. It does not add chat framing or infer unseen input/cache tokens.
// Use it after an interrupted response, not on every streaming delta.
func CountDeepSeek(text string) (int, error) {
	if text == "" {
		return 0, nil
	}
	if len(text) > 32<<20 {
		return 0, errors.New("DeepSeek token counting text exceeds 32 MiB")
	}
	if !utf8.ValidString(text) {
		return 0, errors.New("DeepSeek token counting text is not valid UTF-8")
	}
	encoder, err := deepSeekTokenizer()
	if err != nil {
		return 0, err
	}
	total, start := 0, 0
	for i := 0; i < len(text); i++ {
		if !encoder.specialStarts[text[i]] {
			continue
		}
		length := min(encoder.maxSpecial, len(text)-i)
		for length > 0 && !encoder.special[text[i:i+length]] {
			length--
		}
		if length == 0 {
			continue
		}
		n, err := encoder.countSplit(text[start:i], 0)
		if err != nil {
			return 0, err
		}
		total += n + 1
		i += length - 1
		start = i + 1
	}
	n, err := encoder.countSplit(text[start:], 0)
	return total + n, err
}

func (e *deepSeekEncoder) countSplit(text string, stage int) (int, error) {
	if text == "" {
		return 0, nil
	}
	if stage == len(e.splits) {
		// shortcut: pathological runs use the caller's marked estimate; allow
		// larger exact pieces only after bounding their peak memory and CPU.
		if len(text) > 64<<10 {
			return 0, errors.New("DeepSeek tokenizer piece exceeds 64 KiB")
		}
		return e.countPiece(text), nil
	}
	re := e.splits[stage]
	match, err := re.FindStringMatch(text)
	total, start := 0, 0
	for match != nil && err == nil {
		index, size := match.ByteRange()
		for _, part := range []string{text[start:index], text[index : index+size]} {
			n, countErr := e.countSplit(part, stage+1)
			if countErr != nil {
				return 0, countErr
			}
			total += n
		}
		start = index + size
		match, err = re.FindNextMatch(match)
	}
	if err != nil {
		return 0, err
	}
	n, err := e.countSplit(text[start:], stage+1)
	return total + n, err
}

type deepSeekSymbol struct {
	id, previous, next int
	alive              bool
}
type deepSeekCandidate struct{ left, right, leftID, rightID, rank, id int }
type deepSeekQueue []deepSeekCandidate

func (q deepSeekQueue) Len() int { return len(q) }
func (q deepSeekQueue) Less(i, j int) bool {
	return q[i].rank < q[j].rank || q[i].rank == q[j].rank && q[i].left < q[j].left
}
func (q deepSeekQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *deepSeekQueue) Push(v any)   { *q = append(*q, v.(deepSeekCandidate)) }
func (q *deepSeekQueue) Pop() any     { old := *q; v := old[len(old)-1]; *q = old[:len(old)-1]; return v }

func (e *deepSeekEncoder) queueMerge(q *deepSeekQueue, symbols []deepSeekSymbol, left int) {
	if left < 0 || !symbols[left].alive {
		return
	}
	right := symbols[left].next
	if right < 0 {
		return
	}
	if merge, ok := e.merges[deepSeekPair{symbols[left].id, symbols[right].id}]; ok {
		heap.Push(q, deepSeekCandidate{left, right, symbols[left].id, symbols[right].id, merge.rank, merge.id})
	}
}

func (e *deepSeekEncoder) countPiece(text string) int {
	if text == "" {
		return 0
	}
	symbols := make([]deepSeekSymbol, len(text))
	for i := range len(text) {
		symbols[i] = deepSeekSymbol{e.bytes[text[i]], i - 1, i + 1, true}
	}
	symbols[len(text)-1].next = -1
	queue := deepSeekQueue{}
	for i := range len(text) - 1 {
		e.queueMerge(&queue, symbols, i)
	}
	count := len(text)
	for len(queue) > 0 {
		merge := heap.Pop(&queue).(deepSeekCandidate)
		left, right := &symbols[merge.left], &symbols[merge.right]
		if !left.alive || !right.alive || left.next != merge.right || left.id != merge.leftID || right.id != merge.rightID {
			continue
		}
		left.id, left.next, right.alive = merge.id, right.next, false
		if right.next >= 0 {
			symbols[right.next].previous = merge.left
		}
		count--
		e.queueMerge(&queue, symbols, left.previous)
		e.queueMerge(&queue, symbols, merge.left)
	}
	return count
}
