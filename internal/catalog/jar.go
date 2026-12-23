package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/arixbit/xiaomu-mobile/internal/httpx"
	"github.com/arixbit/xiaomu-mobile/internal/iptv"
	"github.com/arixbit/xiaomu-mobile/internal/proxy"
)

// CatVod permits both JSON objects and JSON-encoded strings for headers.
type jarHeaders map[string]string

func (h *jarHeaders) UnmarshalJSON(b []byte) error {
	var raw string
	if json.Unmarshal(b, &raw) == nil {
		if strings.TrimSpace(raw) == "" {
			return nil
		}
		b = []byte(raw)
	}
	return json.Unmarshal(b, (*map[string]string)(h))
}

type jarURL struct {
	Name, Label, URL string
	Header, Headers  jarHeaders
}

func (j *jarURL) UnmarshalJSON(b []byte) error {
	if json.Unmarshal(b, &j.URL) == nil {
		return nil
	}
	type object jarURL
	return json.Unmarshal(b, (*object)(j))
}

func jarFlag(v json.RawMessage) bool {
	switch strings.ToLower(strings.TrimSpace(strings.Trim(string(v), "\""))) {
	case "", "0", "false", "null":
		return false
	}
	return true
}

// ReadJarPlayback keeps CatVod-specific forms out of native site adapters.
func ReadJarPlayback(raw string) (Playback, error) {
	var doc struct {
		URL, Parse, JX   json.RawMessage
		PlayURL, Danmaku string
		Header, Headers  jarHeaders
	}
	invalid := errors.New("jarspider: 播放结果格式无效")
	// Player metadata only. Bound both decoded input and the work of
	// expanding common headers across renditions.
	if len(raw) > 1<<20 {
		return Playback{}, invalid
	}
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "{") {
		if json.Unmarshal([]byte(raw), &doc) != nil {
			return Playback{}, invalid
		}
	} else {
		doc.URL, _ = json.Marshal(raw)
	}
	play := Playback{Jar: true, Parse: jarFlag(doc.Parse), JX: jarFlag(doc.JX), PlayURL: strings.TrimSpace(doc.PlayURL), Danmaku: strings.TrimSpace(doc.Danmaku)}
	headers := iptv.MergeHeaders(doc.Headers, doc.Header)
	var items []jarURL
	if len(doc.URL) > 0 && doc.URL[0] == '[' {
		dec := json.NewDecoder(bytes.NewReader(doc.URL))
		if _, err := dec.Token(); err != nil {
			return Playback{}, invalid
		}
		for dec.More() {
			var item jarURL
			if len(items) >= 256 || dec.Decode(&item) != nil {
				return Playback{}, invalid
			}
			items = append(items, item)
		}
	} else {
		var one jarURL
		if json.Unmarshal(doc.URL, &one) != nil {
			return Playback{}, invalid
		}
		items = []jarURL{one}
	}
	budget := 1 << 20
	commonCost := len(play.PlayURL)
	for k, v := range headers {
		commonCost += len(k) + len(v) + 64
	}
	var firstErr error
	// Flat arrays alternate label and URL. Object arrays can additionally
	// override headers per quality.
	for i := 0; i < len(items); i++ {
		item := items[i]
		if item.Label == "" {
			item.Label = item.Name
		}
		if i+1 < len(items) && item.Label == "" && !strings.Contains(item.URL, "://") {
			i++
			label := item.URL
			item = items[i]
			item.Label = label
		}
		target, options, _ := strings.Cut(strings.TrimSpace(item.URL), "|")
		budget -= commonCost + len(target) + len(options)
		for _, m := range []jarHeaders{item.Headers, item.Header} {
			for k, v := range m {
				budget -= len(k) + len(v) + 64
			}
		}
		if budget < 0 {
			return Playback{}, invalid
		}
		h := headers
		if len(item.Headers)+len(item.Header) > 0 {
			h = iptv.MergeHeaders(headers, iptv.MergeHeaders(item.Headers, item.Header))
		}
		if options != "" {
			values, err := url.ParseQuery(options)
			if err != nil {
				return Playback{}, invalid
			}
			extra := map[string]string{}
			for k := range values {
				extra[k] = values.Get(k)
			}
			h = iptv.MergeHeaders(h, extra)
		}
		if target == "" {
			continue
		}
		switch {
		case strings.HasPrefix(target, proxy.SpiderPrefix):
			if _, err := proxy.SpiderParams(target); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
		case isPanShareRef(target):
			if firstErr == nil {
				firstErr = errors.New("JAR 暂不支持调用网盘账号")
			}
			continue
		case !httpx.PublicHTTPS(play.PlayURL + target):
			if firstErr == nil {
				firstErr = httpx.ErrPublicHTTPS
			}
			continue
		}
		q := strings.ToLower(strings.TrimSpace(item.Label))
		switch {
		case strings.Contains(q, "1080"):
			q = "super"
		case strings.Contains(q, "4k") || strings.Contains(q, "2160"):
			q = "4k"
		case strings.Contains(q, "2k") || strings.Contains(q, "1440"):
			q = "2k"
		case strings.Contains(q, "原画") || strings.Contains(q, "原始"):
			q = "original"
		}
		play.Streams = append(play.Streams, Stream{Label: item.Label, Quality: q, URL: target, Headers: h, NativePlayable: true, IsOriginal: q == "original"})
	}
	if len(play.Streams) == 0 {
		if firstErr != nil {
			return Playback{}, firstErr
		}
		return Playback{}, invalid
	}
	if len(play.Streams) == 1 {
		play.URL, play.Headers = play.Streams[0].URL, play.Streams[0].Headers
		play.Streams = nil
	}
	return play, nil
}
