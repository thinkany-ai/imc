package imtext

import "testing"

func TestSplitAndTables(t *testing.T) {
	if got := Split("a <|split|> b<|split|>  "); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("split: %q", got)
	}
	in := "x\n| k | v |\n|---|---|\n| a | 1 |\ny"
	if got := FlattenTables(in); got != "x\nk: v\na: 1\ny" {
		t.Fatalf("table: %q", got)
	}
}
