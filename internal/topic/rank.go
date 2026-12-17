package topic

import (
	"cmp"
	"slices"

	"github.com/FoamScience/beads-tui/internal/bd"
	"github.com/FoamScience/beads-tui/internal/embed"
)

const (
	byWords   = 25 // beads the model chooses from that rank best by words
	byMeaning = 10 // and those only close in meaning
)

// Candidate is what matching needs of a bead, copied so that it can run off the UI goroutine.
type Candidate struct {
	ID                                 string
	status, title, parent, description string
}

// Pool copies the beads the topic may take: no epics, none dropped by hand, only those of its repo.
func (t *Topic) Pool(s *bd.Snapshot) []Candidate {
	var out []Candidate
	for _, is := range s.Issues {
		if is.IssueType == "epic" || slices.Contains(t.Dropped, is.ID) || t.Repo != "" && !inRepo(s, is, t.Repo) {
			continue
		}
		c := Candidate{ID: is.ID, status: is.Status, title: is.Title, description: is.Description}
		if p := s.ByID[is.Parent]; p != nil {
			c.parent = p.Title
		}
		out = append(out, c)
	}
	return out
}

// Meaning ranks the pool by how close the beads are to the topic's name in meaning, with a model2vec
// model from the Hugging Face cache. A bead counts by its title or its whole text, whichever is closer.
func Meaning(name string, pool []Candidate) ([]string, error) {
	dir, err := embed.Find(embed.DefaultModel)
	if err != nil {
		return nil, err
	}
	m, err := embed.Open(dir)
	if err != nil {
		return nil, err
	}
	defer m.Close()
	type hit struct {
		id    string
		score float64
	}
	q, hits := m.Embed(name), make([]hit, len(pool))
	for i, c := range pool {
		hits[i] = hit{c.ID, max(embed.Cosine(q, m.Embed(c.title)), embed.Cosine(q, m.Embed(c.title+"\n"+c.description)))}
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return cmp.Compare(b.score, a.score) })
	var out []string
	for _, h := range hits {
		if h.score > 0 {
			out = append(out, h.id)
		}
	}
	return out, nil
}

// Join lists what the model is to choose from: the best beads by words, then the closest in meaning that
// those lack. The rankings are not fused, because on this DB that pushed good word matches out.
func Join(pool []Candidate, words, meaning []string) []Candidate {
	byID := make(map[string]Candidate, len(pool))
	for _, c := range pool {
		byID[c.ID] = c
	}
	var out []Candidate
	take := func(ids []string, n int) {
		for _, id := range ids {
			if c, ok := byID[id]; ok && n > 0 {
				out = append(out, c)
				delete(byID, id)
				n--
			}
		}
	}
	take(words, byWords)
	take(meaning, byMeaning)
	return out
}
