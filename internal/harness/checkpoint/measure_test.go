package checkpoint

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestMeasureWriteOverhead measures what recording adds to Write/Edit: a
// session already holding 100 records, then one turn writing 200 small files
// (each written twice, as an Edit after a Write would). Off by default (it
// fsyncs a few hundred times); run with AMADEUS_CHECKPOINT_MEASURE=1 -v.
func TestMeasureWriteOverhead(t *testing.T) {
	if os.Getenv("AMADEUS_CHECKPOINT_MEASURE") == "" {
		t.Skip("set AMADEUS_CHECKPOINT_MEASURE=1 to measure")
	}
	s, w := openTest(t, Limits{}), workdir(t)
	rec := s.Recorder("s", "t-000")
	for i := 0; i < 99; i++ {
		rec.BeginTurn(fmt.Sprintf("t-%03d", i))
		p := filepath.Join(w, fmt.Sprintf("old-%03d", i))
		put(t, p, "old")
		write(t, rec, p, "new")
	}
	rec.BeginTurn("big")
	paths := make([]string, 200)
	for i := range paths {
		paths[i] = filepath.Join(w, fmt.Sprintf("f-%03d.txt", i))
		put(t, paths[i], "eski içerik\n")
	}

	plain := func() time.Duration {
		start := time.Now()
		for _, p := range paths {
			if err := os.WriteFile(p, []byte("yeni içerik\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return time.Since(start)
	}
	base := plain()

	start := time.Now()
	for _, p := range paths {
		write(t, rec, p, "yeni içerik 1\n")
	}
	first := time.Since(start)
	start = time.Now()
	for _, p := range paths {
		write(t, rec, p, "yeni içerik 2\n")
	}
	second := time.Since(start)

	t.Logf("200 dosya, checkpoint'siz yazma: %v toplam", base)
	t.Logf("ilk yazma (ön-görüntü + bildirim): %v toplam, %v/yazma (ek: %v/yazma)",
		first, first/200, (first-base)/200)
	t.Logf("ikinci yazma (aynı tur, aynı dosya): %v toplam, %v/yazma (ek: %v/yazma)",
		second, second/200, (second-base)/200)
}
