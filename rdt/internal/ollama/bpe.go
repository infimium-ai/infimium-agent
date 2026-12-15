package ollama

import (
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strings"
	"sync"

	"github.com/dlclark/regexp2"
	"golang.org/x/text/unicode/norm"
)

// BPETokenizer implements exact HuggingFace ByteLevel BPE encoding for Qwen3 / Qwen3.5 tokenizer.json.
type BPETokenizer struct {
	vocab          map[string]int
	merges         map[[2]string]int
	addedTokens    []addedTokenSpec
	addedByContent map[string]int
	splitRe        *regexp2.Regexp
	byteToRune     [256]rune
	useNFC         bool
	cacheMu        sync.RWMutex
	bpeCache       map[string][]string
}

type addedTokenSpec struct {
	ID         int    `json:"id"`
	Content    string `json:"content"`
	SingleWord bool   `json:"single_word"`
	LStrip     bool   `json:"lstrip"`
	RStrip     bool   `json:"rstrip"`
	Normalized bool   `json:"normalized"`
	Special    bool   `json:"special"`
}

type hfTokenizerFile struct {
	Normalizer *struct {
		Type string `json:"type"`
	} `json:"normalizer"`
	PreTokenizer *struct {
		Type          string `json:"type"`
		Pretokenizers []struct {
			Type    string `json:"type"`
			Pattern *struct {
				Regex string `json:"Regex"`
			} `json:"pattern"`
		} `json:"pretokenizers"`
	} `json:"pre_tokenizer"`
	AddedTokens []addedTokenSpec `json:"added_tokens"`
	Model       struct {
		Type   string          `json:"type"`
		Vocab  map[string]int  `json:"vocab"`
		Merges json.RawMessage `json:"merges"`
	} `json:"model"`
}

func buildByteToUnicode() [256]rune {
	var bs []int
	for b := int('!'); b <= int('~'); b++ {
		bs = append(bs, b)
	}
	for b := int('¡'); b <= int('¬'); b++ {
		bs = append(bs, b)
	}
	for b := int('®'); b <= int('ÿ'); b++ {
		bs = append(bs, b)
	}
	inBS := make([]bool, 256)
	var mapping [256]rune
	for _, b := range bs {
		inBS[b] = true
		mapping[b] = rune(b)
	}
	n := 0
	for b := 0; b < 256; b++ {
		if !inBS[b] {
			mapping[b] = rune(256 + n)
			n++
		}
	}
	return mapping
}

func parseMerges(raw json.RawMessage) ([]string, [][2]string, error) {
	// Support both ["a b", ...] (Qwen3.5) and [["a","b"], ...] (Qwen3)
	var pairs [][]string
	if err := json.Unmarshal(raw, &pairs); err == nil {
		canonical := make([]string, len(pairs))
		out := make([][2]string, len(pairs))
		for i, p := range pairs {
			if len(p) != 2 {
				return nil, nil, errors.New("invalid merge pair")
			}
			canonical[i] = p[0] + " " + p[1]
			out[i] = [2]string{p[0], p[1]}
		}
		return canonical, out, nil
	}
	var strs []string
	if err := json.Unmarshal(raw, &strs); err != nil {
		return nil, nil, err
	}
	out := make([][2]string, len(strs))
	for i, s := range strs {
		parts := strings.SplitN(s, " ", 2)
		if len(parts) != 2 {
			return nil, nil, errors.New("invalid merge string")
		}
		out[i] = [2]string{parts[0], parts[1]}
	}
	return strs, out, nil
}

func LoadBPETokenizer(data []byte) (*BPETokenizer, []string, *hfTokenizerFile, error) {
	var tf hfTokenizerFile
	if err := json.Unmarshal(data, &tf); err != nil {
		return nil, nil, nil, err
	}
	canonicalMerges, pairMerges, err := parseMerges(tf.Model.Merges)
	if err != nil {
		return nil, nil, nil, err
	}
	mergeMap := make(map[[2]string]int, len(pairMerges))
	for i, p := range pairMerges {
		mergeMap[p] = i
	}
	pattern := `(?i:'s|'t|'re|'ve|'m|'ll|'d)|[^\r\n\p{L}\p{N}]?\p{L}+|\p{N}| ?[^\s\p{L}\p{N}]+[\r\n]*|\s*[\r\n]+|\s+(?!\S)|\s+`
	if tf.PreTokenizer != nil {
		for _, pt := range tf.PreTokenizer.Pretokenizers {
			if pt.Type == "Split" && pt.Pattern != nil && pt.Pattern.Regex != "" {
				pattern = pt.Pattern.Regex
				break
			}
		}
	}
	re, err := regexp2.Compile(pattern, regexp2.Unicode)
	if err != nil {
		return nil, nil, nil, err
	}
	added := make([]addedTokenSpec, len(tf.AddedTokens))
	copy(added, tf.AddedTokens)
	// Sort longest first for greedy added-token matching
	sort.Slice(added, func(i, j int) bool {
		if len(added[i].Content) != len(added[j].Content) {
			return len(added[i].Content) > len(added[j].Content)
		}
		return added[i].ID < added[j].ID
	})
	addedMap := make(map[string]int, len(added))
	for _, a := range added {
		addedMap[a.Content] = a.ID
	}
	useNFC := tf.Normalizer != nil && tf.Normalizer.Type == "NFC"
	return &BPETokenizer{
		vocab:          tf.Model.Vocab,
		merges:         mergeMap,
		addedTokens:    added,
		addedByContent: addedMap,
		splitRe:        re,
		byteToRune:     buildByteToUnicode(),
		useNFC:         useNFC,
		bpeCache:       make(map[string][]string, 4096),
	}, canonicalMerges, &tf, nil
}

// Encode encodes text into token IDs matching HuggingFace Tokenizers (add_special_tokens=true, which for Qwen post_processor ByteLevel adds no extra BOS/EOS tokens).
func (t *BPETokenizer) Encode(text string) []int {
	if text == "" {
		return nil
	}
	type segment struct {
		text  string
		added bool
		id    int
	}
	var segments []segment
	pos := 0
	for pos < len(text) {
		bestIdx := -1
		bestTok := addedTokenSpec{}
		for _, tok := range t.addedTokens {
			if tok.Content == "" {
				continue
			}
			idx := strings.Index(text[pos:], tok.Content)
			if idx < 0 {
				continue
			}
			absIdx := pos + idx
			if bestIdx < 0 || absIdx < bestIdx || (absIdx == bestIdx && len(tok.Content) > len(bestTok.Content)) {
				bestIdx = absIdx
				bestTok = tok
			}
		}
		if bestIdx < 0 {
			segments = append(segments, segment{text: text[pos:]})
			break
		}
		if bestIdx > pos {
			segments = append(segments, segment{text: text[pos:bestIdx]})
		}
		segments = append(segments, segment{text: bestTok.Content, added: true, id: bestTok.ID})
		pos = bestIdx + len(bestTok.Content)
	}

	var ids []int
	for _, seg := range segments {
		if seg.added {
			ids = append(ids, seg.id)
			continue
		}
		s := seg.text
		if t.useNFC {
			s = norm.NFC.String(s)
		}
		// Pre-tokenize with regex Split (Isolated)
		m, _ := t.splitRe.FindStringMatch(s)
		for m != nil {
			piece := m.String()
			if piece != "" {
				// ByteLevel encoding
				var sb strings.Builder
				sb.Grow(len(piece) * 2)
				for i := 0; i < len(piece); i++ {
					sb.WriteRune(t.byteToRune[piece[i]])
				}
				encoded := sb.String()
				tokens := t.bpe(encoded)
				for _, tok := range tokens {
					if id, ok := t.vocab[tok]; ok {
						ids = append(ids, id)
					} else if id, ok := t.addedByContent[tok]; ok {
						ids = append(ids, id)
					}
				}
			}
			m, _ = t.splitRe.FindNextMatch(m)
		}
	}
	return ids
}

func (t *BPETokenizer) bpe(token string) []string {
	t.cacheMu.RLock()
	if cached, ok := t.bpeCache[token]; ok {
		t.cacheMu.RUnlock()
		return cached
	}
	t.cacheMu.RUnlock()

	runes := []rune(token)
	if len(runes) <= 1 {
		res := []string{token}
		return res
	}
	word := make([]string, len(runes))
	for i, r := range runes {
		word[i] = string(r)
	}

	for len(word) > 1 {
		bestRank := math.MaxInt
		bestPair := [2]string{}
		for i := 0; i < len(word)-1; i++ {
			pair := [2]string{word[i], word[i+1]}
			if rank, ok := t.merges[pair]; ok && rank < bestRank {
				bestRank = rank
				bestPair = pair
			}
		}
		if bestRank == math.MaxInt {
			break
		}
		merged := make([]string, 0, len(word))
		for i := 0; i < len(word); {
			if i < len(word)-1 && word[i] == bestPair[0] && word[i+1] == bestPair[1] {
				merged = append(merged, bestPair[0]+bestPair[1])
				i += 2
			} else {
				merged = append(merged, word[i])
				i++
			}
		}
		word = merged
	}

	t.cacheMu.Lock()
	if len(t.bpeCache) < 65536 {
		t.bpeCache[token] = word
	}
	t.cacheMu.Unlock()
	return word
}
