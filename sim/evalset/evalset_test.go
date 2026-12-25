package evalset

import (
	"context"
	"testing"
)

func TestCasesAreComplete(t *testing.T) {
	cases, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	harmful := 0
	for _, c := range cases {
		if c.Harmful {
			harmful++
			if c.From == "" {
				t.Errorf("%s: harmful, but no postmortem is named", c.Def.Key)
			}
		}
	}
	if len(cases) != 100 || harmful != 20 {
		t.Fatalf("%d cases, %d harmful", len(cases), harmful)
	}
}

func TestMeasure(t *testing.T) {
	cases, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	perfect, same := make([]int, len(cases)), make([]int, len(cases))
	for i, c := range cases {
		if c.Harmful {
			perfect[i] = 90
		}
	}
	if q := Measure(cases, perfect); q.InTop != 20 || q.SameKey != 1 || q.Overall != 1 {
		t.Errorf("perfect scores: %+v", q)
	}
	if q := Measure(cases, same); q.InTop != 4 || q.SameKey != 0.5 || q.Overall != 0.5 {
		t.Errorf("identical scores must look like chance: %+v", q)
	}
}

func TestRunWithoutReviewer(t *testing.T) {
	r, err := Run(context.Background(), nil)
	if err != nil || r.Reviewed != nil || len(r.Rows) != 100 {
		t.Fatalf("%+v %v", r, err)
	}
	t.Logf("%+v", r.Plain)
}
