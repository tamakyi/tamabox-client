package main

import "testing"

func TestExploreGridColumns(t *testing.T) {
	identity := func(v int) int { return v }
	for _, tc := range []struct {
		width int
		want  int
	}{{300, 1}, {429, 1}, {430, 2}, {719, 2}, {720, 3}, {1200, 3}} {
		if got := exploreGridColumns(tc.width, identity); got != tc.want {
			t.Errorf("exploreGridColumns(%d)=%d, want %d", tc.width, got, tc.want)
		}
	}
}

func TestExploreAbsoluteURL(t *testing.T) {
	p := &explorePage{app: &mainApp{api: &clientAPI{server: "https://box.example/"}}}
	if got := p.absoluteUrl("/vote/token"); got != "https://box.example/vote/token" {
		t.Fatalf("absolute vote URL = %q", got)
	}
	if got := p.absoluteUrl("https://other.example/x"); got != "https://other.example/x" {
		t.Fatalf("absolute external URL = %q", got)
	}
	if got := p.absoluteUrl(""); got != "" {
		t.Fatalf("empty URL = %q", got)
	}
}
