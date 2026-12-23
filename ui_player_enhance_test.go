package main

import (
	"testing"
	"time"
)

func TestSkipChapterTarget(t *testing.T) {
	chs := []playerChapter{
		{Title: "IntroStart", Start: 0},
		{Title: "正片", Start: 90 * time.Second},
		{Title: "片尾", Start: 40 * time.Minute},
		{Title: "下集预告", Start: 42 * time.Minute},
	}
	if label, target, ok := skipChapterTarget(chs, 10*time.Second); !ok || label != "跳过片头" || target != 90*time.Second {
		t.Fatalf("intro = %q %v %v", label, target, ok)
	}
	if _, _, ok := skipChapterTarget(chs, 10*time.Minute); ok {
		t.Fatal("正片不应出现跳过按钮")
	}
	if label, target, ok := skipChapterTarget(chs, 41*time.Minute); !ok || label != "跳过片尾" || target != 42*time.Minute {
		t.Fatalf("credits = %q %v %v", label, target, ok)
	}
	if _, _, ok := skipChapterTarget(nil, time.Second); ok {
		t.Fatal("无章节不应跳过")
	}
	// Last chapter has nowhere to skip to.
	if _, _, ok := skipChapterTarget(chs[:1], time.Second); ok {
		t.Fatal("末章不应跳过")
	}
}
