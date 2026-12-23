package danmaku

import (
	"strings"
	"testing"
	"time"
)

func TestParseBlockedTerms(t *testing.T) {
	got := ParseBlockedTerms(" 剧透，广告, SPOILER；剧透\nTest ")
	want := []string{"剧透", "广告", "spoiler", "test"}
	if len(got) != len(want) {
		t.Fatalf("terms = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("terms[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if terms := ParseBlockedTerms(" , ， ; "); len(terms) != 0 {
		t.Fatalf("expected empty terms, got %v", terms)
	}
	long := strings.Repeat("字", 80)
	if terms := ParseBlockedTerms(long); len(terms) != 1 || len([]rune(terms[0])) != 50 {
		t.Fatalf("long term was not bounded: %v", terms)
	}
}

func TestFilterTypesColorKeywordsAndMergeRepeat(t *testing.T) {
	source := []Comment{
		{Time: 0, Mode: 1, Color: 0xffffff, Text: "前方高能"},
		{Time: 1 * time.Second, Mode: 1, Color: 0xffffff, Text: "前方高能"},
		{Time: 2 * time.Second, Mode: 1, Color: 0xffffff, Text: " 前方高能 "},
		{Time: 4 * time.Second, Mode: 1, Color: 0xffffff, Text: "前方高能"},
		{Time: 5 * time.Second, Mode: 5, Color: 0xffffff, Text: "顶部评论"},
		{Time: 6 * time.Second, Mode: 4, Color: 0xffffff, Text: "底部评论"},
		{Time: 7 * time.Second, Mode: 1, Color: 0xff0000, Text: "红色弹幕"},
		{Time: 8 * time.Second, Mode: 1, Color: 0xffffff, Text: "这里有剧透内容"},
	}
	got := Filter(source, FilterOptions{
		HideTop:     true,
		HideBottom:  true,
		HideColor:   true,
		MergeRepeat: true,
		Blocked:     []string{"剧透"},
	})
	if len(got) != 2 {
		t.Fatalf("filtered = %+v, want 2 items", got)
	}
	if got[0].Text != "前方高能 ×3" || got[0].Time != 0 {
		t.Fatalf("first merged item = %+v", got[0])
	}
	if got[1].Text != "前方高能" || got[1].Time != 4*time.Second {
		t.Fatalf("second window item = %+v", got[1])
	}
	// Original slice must not be mutated.
	if source[0].Text != "前方高能" {
		t.Fatalf("source was mutated: %+v", source[0])
	}
}
