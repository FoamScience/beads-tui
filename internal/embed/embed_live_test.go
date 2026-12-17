package embed

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

// TestMatchesModel2vecLive compares with vectors the model2vec Python library gave for the same texts:
// a JSON list of {"text","vector"} in BT_EMBED_ORACLE, made with DefaultModel and no length limit.
func TestMatchesModel2vecLive(t *testing.T) {
	path := os.Getenv("BT_EMBED_ORACLE")
	if path == "" {
		t.Skip("live check: set BT_EMBED_ORACLE to vectors of the model2vec library")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var want []struct {
		Text   string
		Vector []float64
	}
	if err := json.Unmarshal(b, &want); err != nil || len(want) == 0 {
		t.Fatalf("%d texts, %v", len(want), err)
	}
	dir, err := Find(DefaultModel)
	if err != nil {
		t.Fatal(err)
	}
	m, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	bad := 0
	for _, w := range want {
		got, worst := m.Embed(w.Text), 0.0
		for i := range got {
			worst = max(worst, math.Abs(float64(got[i])-w.Vector[i]))
		}
		if len(got) != len(w.Vector) || worst > 1e-5 {
			if bad++; bad < 5 {
				t.Errorf("off by %g on %.200q", worst, w.Text)
			}
		}
	}
	t.Logf("%d of %d texts differ", bad, len(want))
}
