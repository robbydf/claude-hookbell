package qflow

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/robbydf/claude-hookbell/internal/channel"
)

func one(q Question) Flow { return Flow{Questions: []Question{q}} }

func TestViewSingle(t *testing.T) {
	f := one(Question{Text: "Which DB?", Labels: []string{"Postgres", "SQLite", "Mongo"}, Descs: []string{"relational", "", ""}})
	v := View(f, 0, true, true, 1000, 40)
	want := []string{"Which DB?", "1. Postgres: relational", "2. SQLite", "3. Mongo"}
	if !reflect.DeepEqual(v.Lines, want) {
		t.Fatalf("lines = %q", v.Lines)
	}
	wantRows := [][]Button{{{"Postgres", "0o0"}}, {{"SQLite", "0o1"}}, {{"Mongo", "0o2"}}, {{"✍️ Other", "0x"}}}
	if !reflect.DeepEqual(v.Rows, wantRows) {
		t.Fatalf("rows = %v", v.Rows)
	}
	if v.Header != "" || !v.Fits {
		t.Fatalf("header %q fits %v", v.Header, v.Fits)
	}
}

func TestViewSummaryNoDescriptions(t *testing.T) {
	f := one(Question{Text: "Q", Labels: []string{"Postgres"}, Descs: []string{"relational"}})
	if v := View(f, 0, false, true, 1000, 40); v.Lines[1] != "1. Postgres" {
		t.Fatalf("lines = %q", v.Lines)
	}
}

func TestViewMultiToggles(t *testing.T) {
	f := one(Question{Text: "Q", Labels: []string{"A", "B"}, Multi: true})
	f.Picks = []int{1}
	v := View(f, 0, false, true, 1000, 40)
	want := [][]Button{{{"☐ A", "0t0"}}, {{"☑ B", "0t1"}}, {{"✅ Done", "0k"}}, {{"✍️ Other", "0x"}}}
	if !reflect.DeepEqual(v.Rows, want) {
		t.Fatalf("rows = %v", v.Rows)
	}
}

func TestViewOtherHidden(t *testing.T) {
	f := one(Question{Text: "Q", Labels: []string{"A"}})
	v := View(f, 0, false, false, 1000, 40)
	if !reflect.DeepEqual(v.Rows, [][]Button{{{"A", "0o0"}}}) {
		t.Fatalf("rows = %v", v.Rows)
	}
}

func TestViewOtherOnly(t *testing.T) {
	f := one(Question{Text: "Q", Labels: []string{"A", "B"}, OtherOnly: true})
	v := View(f, 0, false, true, 1000, 40)
	if !reflect.DeepEqual(v.Lines, []string{"Q", "1. A", "2. B"}) {
		t.Fatalf("lines = %q", v.Lines)
	}
	if !reflect.DeepEqual(v.Rows, [][]Button{{{"✍️ Other", "0x"}}}) || !v.Fits {
		t.Fatalf("rows = %v fits %v", v.Rows, v.Fits)
	}
}

func TestViewHeader(t *testing.T) {
	f := Flow{Questions: []Question{{Text: "a"}, {Text: "b"}, {Text: "c"}, {Text: "d"}}, Step: 2}
	if h := View(f, 2, false, true, 1000, 40).Header; h != "Question 3/4" {
		t.Fatalf("header = %q", h)
	}
}

func TestMarkFit(t *testing.T) {
	mk := func() Flow {
		return Flow{Questions: []Question{
			{Text: "ok", Labels: []string{"x", "y"}},
			{Text: "same", Labels: []string{"abcdefghijAAA", "abcdefghijBBB"}},
		}}
	}
	f := mk()
	if !MarkFit(&f, 1000, 10, true) {
		t.Fatal("want true")
	}
	if f.Questions[0].OtherOnly || !f.Questions[1].OtherOnly || f.Questions[1].Cut {
		t.Fatalf("flags = %+v", f.Questions)
	}
	f = mk()
	if MarkFit(&f, 1000, 10, false) {
		t.Fatal("want false without Other")
	}
	f = one(Question{Text: "q", Labels: []string{"abcdefghij", "abcdefghij"}})
	if !MarkFit(&f, 1000, 10, false) {
		t.Fatal("identical short labels are not cut; they do not count as a cut collision")
	}
}

func TestViewCutQuestion(t *testing.T) {
	f := one(Question{Text: strings.Repeat("x", 200), Labels: []string{"A"}})
	if !MarkFit(&f, 100, 40, true) {
		t.Fatal("want true")
	}
	q := f.Questions[0]
	if !q.OtherOnly || !q.Cut {
		t.Fatalf("flags = %+v", q)
	}
	l := View(f, 0, false, true, 100, 40).Lines[0]
	if !strings.HasSuffix(l, " (question cut — full text in the app/terminal)") || utf8.RuneCountInString(l) > 100 {
		t.Fatalf("line = %q", l)
	}
}

func TestViewOtherOnlyNoOther(t *testing.T) {
	f := one(Question{Text: "Q", Labels: []string{"A"}, OtherOnly: true})
	v := View(f, 0, false, false, 1000, 40)
	if len(v.Rows) != 0 || v.Fits {
		t.Fatalf("rows = %v fits %v", v.Rows, v.Fits)
	}
	if got := v.Lines[len(v.Lines)-1]; got != "Answer this one on another channel or in the app/terminal." {
		t.Fatalf("last = %q", got)
	}
}

func TestViewSanitizes(t *testing.T) {
	raw := "a\u202eb\nc"
	f := one(Question{Text: raw, Labels: []string{raw}})
	v := View(f, 0, false, true, 1000, 40)
	want := channel.Sanitize(raw)
	if v.Lines[0] != want || v.Rows[0][0].Text != want || v.Lines[1] != "1. "+want {
		t.Fatalf("lines %q rows %v", v.Lines, v.Rows)
	}
}

func TestViewDescSanitized(t *testing.T) {
	raw := "d\u202ex\ny"
	f := one(Question{Text: "Q", Labels: []string{"A"}, Descs: []string{raw}})
	if got := View(f, 0, true, true, 1000, 40).Lines[1]; got != "1. A: "+channel.Sanitize(raw) {
		t.Fatalf("line = %q", got)
	}
}

func TestViewMultiOtherOnly(t *testing.T) {
	f := one(Question{Text: "Q", Labels: []string{"A", "B"}, Multi: true, OtherOnly: true})
	if v := View(f, 0, false, true, 1000, 40); !reflect.DeepEqual(v.Rows, [][]Button{{{"✍️ Other", "0x"}}}) {
		t.Fatalf("rows = %v", v.Rows)
	}
}

func TestMarkFitEmptyLabel(t *testing.T) {
	f := one(Question{Text: "Q", Labels: []string{"A", "\u202e"}})
	if !MarkFit(&f, 1000, 40, true) || !f.Questions[0].OtherOnly {
		t.Fatalf("flags = %+v", f.Questions)
	}
}

func TestViewOutOfRange(t *testing.T) {
	f := one(Question{Text: "Q", Labels: []string{"A"}})
	if View(f, 3, false, true, 1000, 40).Fits {
		t.Fatal("want Fits false")
	}
}

func TestViewDoesNotMutate(t *testing.T) {
	f := one(Question{Text: "Q", Labels: []string{"A", "B"}, Descs: []string{"x", "y"}, Multi: true})
	f.Picks = []int{1}
	before := f.Clone()
	View(f, 0, true, true, 1000, 40)
	if !reflect.DeepEqual(before, f) {
		t.Fatal("flow mutated")
	}
}
