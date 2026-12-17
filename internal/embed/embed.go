// Package embed turns text into model2vec static embeddings, so texts can be compared by meaning. It
// reads the WordPiece potion models as they sit in the Hugging Face cache and downloads nothing.
package embed

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
)

const DefaultModel = "minishlab/potion-retrieval-32M"

const maxWord = 100 // longer words are unknown to the tokenizer

// Model is an open embedding table; Close it after use.
type Model struct {
	vocab map[string]int
	dim   int
	rows  int
	table []byte // float32 rows inside data
	data  []byte // the mapped file
}

// Find returns the folder of a model in the Hugging Face cache, or the folder itself when given one.
func Find(model string) (string, error) {
	if filepath.IsAbs(model) {
		return model, nil
	}
	hub := os.Getenv("HF_HUB_CACHE")
	if hub == "" {
		root := os.Getenv("HF_HOME")
		if root == "" {
			cache, err := os.UserCacheDir()
			if err != nil {
				return "", err
			}
			root = filepath.Join(cache, "huggingface")
		}
		hub = filepath.Join(root, "hub")
	}
	repo := filepath.Join(hub, "models--"+strings.ReplaceAll(model, "/", "--"))
	ref, err := os.ReadFile(filepath.Join(repo, "refs", "main"))
	if err != nil {
		return "", fmt.Errorf("model %s is not in the Hugging Face cache: %w", model, err)
	}
	return filepath.Join(repo, "snapshots", strings.TrimSpace(string(ref))), nil
}

// Open reads a model2vec folder with a lowercasing WordPiece tokenizer and a plain float32 table.
func Open(dir string) (*Model, error) {
	var tok struct {
		Model struct {
			Type  string         `json:"type"`
			Vocab map[string]int `json:"vocab"`
		} `json:"model"`
		Normalizer struct {
			Type      string `json:"type"`
			Lowercase bool   `json:"lowercase"`
		} `json:"normalizer"`
	}
	b, err := os.ReadFile(filepath.Join(dir, "tokenizer.json"))
	if err != nil {
		return nil, err
	}
	// Vocab is a map only for WordPiece, so other tokenizers may fail here already
	if err := json.Unmarshal(b, &tok); err != nil {
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	if tok.Model.Type != "WordPiece" || tok.Normalizer.Type != "BertNormalizer" || !tok.Normalizer.Lowercase {
		return nil, fmt.Errorf("%s: only lowercasing WordPiece models are supported", dir)
	}
	f, err := os.Open(filepath.Join(dir, "model.safetensors"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	data, err := unix.Mmap(int(f.Fd()), 0, int(st.Size()), unix.PROT_READ, unix.MAP_PRIVATE)
	if err != nil {
		return nil, err
	}
	m := &Model{vocab: tok.Model.Vocab, data: data}
	if err := m.locate(); err != nil {
		return nil, errors.Join(fmt.Errorf("%s: %w", dir, err), m.Close())
	}
	return m, nil
}

// locate finds the embeddings tensor in the safetensors file.
func (m *Model) locate() error {
	if len(m.data) < 8 {
		return errors.New("truncated safetensors file")
	}
	n, body := binary.LittleEndian.Uint64(m.data), m.data[8:]
	if n > uint64(len(body)) {
		return errors.New("truncated safetensors header")
	}
	var head map[string]struct {
		DType   string `json:"dtype"`
		Shape   []int  `json:"shape"`
		Offsets [2]int `json:"data_offsets"`
	}
	raw := map[string]json.RawMessage{}
	if err := json.Unmarshal(body[:n], &raw); err != nil {
		return err
	}
	delete(raw, "__metadata__")
	b, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return err
	}
	t, ok := head["embeddings"]
	if !ok || len(head) != 1 || t.DType != "F32" || len(t.Shape) != 2 {
		return errors.New("only a single float32 embeddings table is supported")
	}
	body = body[n:]
	m.rows, m.dim = t.Shape[0], t.Shape[1]
	if t.Offsets[0] < 0 || t.Offsets[1] > len(body) || t.Offsets[1]-t.Offsets[0] != m.rows*m.dim*4 {
		return errors.New("embeddings table does not fit the file")
	}
	m.table = body[t.Offsets[0]:t.Offsets[1]]
	return nil
}

func (m *Model) Close() error { return unix.Munmap(m.data) }

// Embed is the normalized mean of the text's token vectors, or nil for a text without known tokens.
func (m *Model) Embed(text string) []float32 {
	sum, n := make([]float64, m.dim), 0
	for _, id := range m.tokens(text) {
		if id < 0 || id >= m.rows {
			continue
		}
		row := m.table[id*m.dim*4:]
		for i := range sum {
			sum[i] += float64(math.Float32frombits(binary.LittleEndian.Uint32(row[i*4:])))
		}
		n++
	}
	if n == 0 {
		return nil
	}
	length := 0.0
	for _, x := range sum {
		length += x * x
	}
	length = math.Sqrt(length)
	if length == 0 {
		return nil
	}
	out := make([]float32, m.dim)
	for i, x := range sum {
		out[i] = float32(x / length)
	}
	return out
}

// Cosine compares two embeddings; a missing one is like nothing.
func Cosine(a, b []float32) float64 {
	if len(a) != len(b) {
		return 0
	}
	s := 0.0
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}

// tokens splits a text as BERT's uncased WordPiece tokenizer does, leaving unknown words out.
func (m *Model) tokens(text string) []int {
	var out []int
	for _, w := range words(text) {
		out = append(out, m.pieces(w)...)
	}
	return out
}

func (m *Model) pieces(word []rune) []int {
	if len(word) > maxWord {
		return nil
	}
	var out []int
	for at := 0; at < len(word); {
		prefix := ""
		if at > 0 {
			prefix = "##"
		}
		end, id := len(word), -1
		for ; end > at; end-- {
			if i, ok := m.vocab[prefix+string(word[at:end])]; ok {
				id = i
				break
			}
		}
		if id < 0 {
			return nil
		}
		out, at = append(out, id), end
	}
	return out
}

// words lowercases, drops accents and control characters, and splits at spaces, punctuation and CJK characters.
func words(text string) [][]rune {
	var out [][]rune
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out, cur = append(out, cur), nil
		}
	}
	for _, r := range norm.NFD.String(text) {
		switch {
		case unicode.IsSpace(r):
			flush()
		case r == 0 || r == unicode.ReplacementChar || unicode.In(r, unicode.C, unicode.Mn):
		case unicode.IsPunct(r) || r < 128 && unicode.IsSymbol(r) || unicode.Is(unicode.Han, r):
			flush()
			out = append(out, []rune{r})
		default:
			cur = append(cur, unicode.ToLower(r))
		}
	}
	flush()
	return out
}
