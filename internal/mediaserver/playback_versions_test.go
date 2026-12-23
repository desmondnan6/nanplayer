package mediaserver

import "testing"

func TestPickPlaybackSourceForPinnedVersion(t *testing.T) {
	direct, remux := true, true
	sources := []rawSource{
		{ID: "v1", Name: "1080p", Container: "mkv", Protocol: "File", DirectPlay: &direct},
		{ID: "v2", Name: "4K", Container: "mkv", Protocol: "File", DirectStream: &remux},
	}
	// Unpinned: direct play wins.
	if got, ok := pickPlaybackSourceFor(sources, ""); !ok || got.ID != "v1" {
		t.Fatalf("unpinned pick = %+v ok=%v, want v1", got, ok)
	}
	// Pinned: the chosen version plays even at a lower rank.
	if got, ok := pickPlaybackSourceFor(sources, "v2"); !ok || got.ID != "v2" {
		t.Fatalf("pinned pick = %+v ok=%v, want v2", got, ok)
	}
	// Pinned version gone: fall back to the best playable.
	if got, ok := pickPlaybackSourceFor(sources, "gone"); !ok || got.ID != "v1" {
		t.Fatalf("stale pin pick = %+v ok=%v, want v1", got, ok)
	}
	versions := playbackVersionsOf(sources)
	if len(versions) != 2 || versions[0].ID != "v1" || versions[1].Name != "4K" {
		t.Fatalf("playbackVersionsOf = %+v", versions)
	}
	// Anonymous sources are not selectable versions.
	if got := playbackVersionsOf([]rawSource{{Name: "anon"}}); len(got) != 0 {
		t.Fatalf("anonymous versions = %+v, want none", got)
	}
}
