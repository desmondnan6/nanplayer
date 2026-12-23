package catalog

import (
	"strings"
	"testing"
)

func TestJarPlayback(t *testing.T) {
	play, err := ReadJarPlayback(`{"url":["高清","https://example.com/movie|ua=inline","4K","proxy://do=play"],"header":"{\"User-Agent\":\"common\"}","headers":{"Referrer":"https://example.com/"},"parse":false,"jx":"1","danmaku":"dm"}`)
	if err != nil || len(play.Streams) != 2 || play.URL != "" || play.Parse || !play.JX || play.Danmaku != "dm" {
		t.Fatal(play, err)
	}
	a, b := play.Streams[0], play.Streams[1]
	if a.Headers["User-Agent"] != "inline" || b.Headers["User-Agent"] != "common" || b.Headers["Referer"] != "https://example.com/" || b.Quality != "4k" {
		t.Fatal(a, b)
	}
	play, err = ReadJarPlayback(`{"url":[{"name":"1080P","url":"https://example.com/a","header":{"User-Agent":"A"}},{"label":"原画","url":"https://example.com/b"}]}`)
	if err != nil || len(play.Streams) != 2 || play.Streams[0].Quality != "super" || play.Streams[0].Headers["User-Agent"] != "A" || !play.Streams[1].IsOriginal {
		t.Fatal(play, err)
	}
	play, err = ReadJarPlayback(`{"url":"push://https://example.com/s/x"}`)
	if err == nil || play.PanShare != "" {
		t.Fatal(play, err)
	}
	play, err = ReadJarPlayback(`{"url":"abc","playUrl":"https://example.com/watch?id=","parse":1}`)
	if err != nil || !play.Parse || play.PlayURL == "" || play.URL != "abc" {
		t.Fatal(play, err)
	}
	for _, raw := range []string{`{"url":"proxy://http://example.com"}`, `{"url":"file:///tmp/test"}`, `{"url":[]}`, `{"url":"proxy://do=play&bad=%xx"}`} {
		if _, err := ReadJarPlayback(raw); err == nil {
			t.Fatal(raw)
		}
	}
	if _, err := ReadPlayback(`{"url":"proxy://do=play"}`); err == nil {
		t.Fatal("native adapter accepted spider callback")
	}
}

func TestJarRejectsUnsafeMedia(t *testing.T) {
	for _, raw := range []string{`{"url":"proxy://do=play&url=https%3A%2F%2F127.0.0.1%2Fm"}`, `{"url":"http://127.0.0.1/m"}`, `{"url":"http://10.0.0.1/m"}`, `{"url":"https://127.0.0.1/m"}`, `{"url":"id","playUrl":"https://192.168.1.1/"}`, `{"url":"pan://x?sid=1&fid=2"}`} {
		if _, err := ReadJarPlayback(raw); err == nil {
			t.Error("accepted", raw)
		}
	}
	play, err := ReadJarPlayback(`{"url":"http://example.com/m"}`)
	if err != nil || play.URL != "http://example.com/m" {
		t.Fatal(play, err)
	}
	play, err = ReadJarPlayback(`{"url":"proxy://do=play&url=http%3A%2F%2Fexample.com%2Fm.mp4"}`)
	if err != nil || !strings.HasPrefix(play.URL, "proxy://do=play") {
		t.Fatal(play, err)
	}
	// Mixed rendition arrays skip unsupported/unsafe entries while keeping playable ones.
	play, err = ReadJarPlayback(`{"url":["网盘","https://pan.quark.cn/s/abc","内网","http://10.0.0.1/m.mp4","高清","https://example.com/ok.m3u8"]}`)
	if err != nil || play.URL != "https://example.com/ok.m3u8" || len(play.Streams) != 0 {
		t.Fatalf("mixed renditions failed: play=%+v err=%v", play, err)
	}
}

func TestJarCumulativeMetadataLimit(t *testing.T) {
	raw := `{"header":{"X-Big":"` + strings.Repeat("x", 32768) + `"},"url":[` + strings.Repeat(`"https://example.com/media",`, 40) + `"https://example.com/last"]}`
	if _, err := ReadJarPlayback(raw); err == nil {
		t.Fatal("unbounded common header expansion")
	}
	raw = `{"url":[` + strings.Repeat(`"https://example.com/m",`, 256) + `"https://example.com/m"]}`
	if _, err := ReadJarPlayback(raw); err == nil {
		t.Fatal("unbounded URL list")
	}
}
