package main

import (
	"errors"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
)

func TestPlayerIgnoresLateSourceDetail(t *testing.T) {
	p := &playerState{needsSourceDetail: true}
	s := &shell{player: p}
	older := p.beginPlayerRequest()
	latest := p.beginPlayerRequest()
	t.Cleanup(p.cancel)
	detail := catalog.Detail{Name: "当前片源", Sources: []catalog.Source{
		{Name: "线路一", Episodes: []catalog.Episode{{Name: "第1集"}}},
		{Name: "线路二", Episodes: []catalog.Episode{{Name: "第8集"}, {Name: "第9集"}}},
	}}
	if !s.applyPlayerSource(p, latest, detail, nil, "第9集", 120) {
		t.Fatal("the latest source detail should be accepted")
	}
	if s.applyPlayerSource(p, older, catalog.Detail{Name: "旧片源"}, nil, "第1集", 20) {
		t.Fatal("a late result should never start the old source")
	}
	s.applyPlayerSource(p, older, catalog.Detail{}, errors.New("old request failed"), "第1集", 20)
	if older.Err() == nil || p.detail.Name != detail.Name || p.lineIdx != 1 || p.epIdx != 1 || p.startPos != 120 || p.needsSourceDetail || p.openErr != "" {
		t.Fatalf("the latest source and its matching resume point must survive: %+v", p)
	}
	p.needsSourceDetail = true
	retry := p.beginPlayerRequest()
	t.Cleanup(p.cancel)
	if s.applyPlayerSource(p, retry, catalog.Detail{}, errors.New("detail failed"), "第9集", 120) || !p.needsSourceDetail || p.openErr == "" {
		t.Fatal("on failure, retry must still fetch the selected source's detail")
	}
}

func TestMissingResumeSourceShowsNotice(t *testing.T) {
	s := fakeShell()
	s.resumeCard(cwCard{Title: "示例影片"})
	tt := ui.NewTester(s.view, 320, 700)
	if !tt.HasText("这条记录已不可用") {
		t.Fatal("a non-media record should show an unavailable notice")
	}
}
