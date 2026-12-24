package mediaserver

// Plex Media Server support, mapped onto the same Session/Item/
// Detail/Playback shapes as Emby/Jellyfin so the library, home,
// search, detail and player UI is shared unchanged.
//
// Plex's API is publicly documented (Plex support "Plex Media
// Server URL Commands" and the PMS OpenAPI spec): JSON when the
// request sends Accept: application/json, every response wrapped in
// MediaContainer, auth via the X-Plex-Token header (never put in a
// URL here — the loopback proxy injects the header, so the player
// never sees the token). Login in this version is a manually pasted
// X-Plex-Token: account/password sign-in goes through plex.tv with
// a PIN/OAuth flow and per-server token exchange, which is a
// separate piece of work; the token the user pastes is validated
// against /identity and stored in Secrets like every other token.
//
// Direct play only: the original file part key
// (/library/parts/{id}/{ts}/file.{container}) streams as-is with
// Range support from PMS. No transcoder session is negotiated, so
// a file the player cannot decode will fail in the player rather
// than convert on the server. Plex has no per-item favorite flag,
// so Favorites is empty and SetFavorite reports unsupported; the
// detail page hides the favorite button for Plex.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// plexLibraryPrefix namespaces library section keys inside Item.ID
// so Children/Latest can tell a section from a metadata ratingKey.
const plexLibraryPrefix = "plexlib:"

// ErrPlexNoFavorites reports that Plex has no favorite flag to set.
var ErrPlexNoFavorites = errors.New("Plex 没有收藏功能")

type plexContainer struct {
	MediaContainer struct {
		Size         int            `json:"size"`
		TotalSize    int            `json:"totalSize"`
		FriendlyName string         `json:"friendlyName"`
		MachineID    string         `json:"machineIdentifier"`
		Version      string         `json:"version"`
		Directory    []plexDir      `json:"Directory"`
		Metadata     []plexMetadata `json:"Metadata"`
		Hub          []plexHub      `json:"Hub"`
	} `json:"MediaContainer"`
}

type plexDir struct {
	Key   string `json:"key"`
	Title string `json:"title"`
	Type  string `json:"type"`
	Thumb string `json:"thumb"`
	Art   string `json:"art"`
}

type plexHub struct {
	Type     string         `json:"type"`
	Metadata []plexMetadata `json:"Metadata"`
}

type plexTag struct {
	Tag  string `json:"tag"`
	Role string `json:"role"`
}

type plexStream struct {
	ID           int    `json:"id"`
	StreamType   int    `json:"streamType"` // 1 video, 2 audio, 3 subtitle
	Codec        string `json:"codec"`
	Language     string `json:"language"`
	Title        string `json:"title"`
	DisplayTitle string `json:"displayTitle"`
	Default      bool   `json:"default"`
	Forced       bool   `json:"forced"`
	Key          string `json:"key"` // external subtitle file, when present
}

type plexPart struct {
	ID        int          `json:"id"`
	Key       string       `json:"key"`
	Container string       `json:"container"`
	Size      int64        `json:"size"`
	Stream    []plexStream `json:"Stream"`
}

type plexMedia struct {
	ID        int        `json:"id"`
	Container string     `json:"container"`
	Duration  int64      `json:"duration"`
	Part      []plexPart `json:"Part"`
}

type plexMetadata struct {
	RatingKey            string      `json:"ratingKey"`
	Key                  string      `json:"key"`
	Type                 string      `json:"type"` // movie/show/season/episode/...
	Title                string      `json:"title"`
	Year                 int         `json:"year"`
	Index                int         `json:"index"`
	ParentIndex          int         `json:"parentIndex"`
	ParentRatingKey      string      `json:"parentRatingKey"`
	GrandparentRatingKey string      `json:"grandparentRatingKey"`
	GrandparentTitle     string      `json:"grandparentTitle"`
	Thumb                string      `json:"thumb"`
	Art                  string      `json:"art"`
	ParentThumb          string      `json:"parentThumb"`
	GrandparentThumb     string      `json:"grandparentThumb"`
	Summary              string      `json:"summary"`
	Rating               float64     `json:"rating"`
	AudienceRating       float64     `json:"audienceRating"`
	Duration             int64       `json:"duration"`   // milliseconds
	ViewOffset           int64       `json:"viewOffset"` // resume point, milliseconds
	ViewCount            int         `json:"viewCount"`  // play count, for the hot carousel
	Genre                []plexTag   `json:"Genre"`
	Director             []plexTag   `json:"Director"`
	Role                 []plexTag   `json:"Role"`
	Media                []plexMedia `json:"Media"`
}

// ConnectPlex validates a manually pasted X-Plex-Token against the
// server's /identity and returns a session. deviceID is kept stable
// per saved server like the Emby/Jellyfin device id (it is sent as
// X-Plex-Client-Identifier).
func ConnectPlex(ctx context.Context, baseURL, token, deviceID string) (Session, error) {
	c, err := New(baseURL)
	if err != nil {
		return Session{}, err
	}
	token = cleanHeaderValue(token)
	if token == "" {
		return Session{}, errors.New("请填写 X-Plex-Token")
	}
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		deviceID, err = newDeviceID()
		if err != nil {
			return Session{}, err
		}
	}
	probe := Session{
		BaseURL: c.base, Product: ProductPlex, UserID: "plex",
		AccessToken: token, DeviceID: deviceID,
	}
	var raw plexContainer
	if err := c.do(ctx, probe, http.MethodGet, "/identity", nil, nil, &raw); err != nil {
		if errors.Is(err, ErrUnauthorized) {
			return Session{}, errors.New("X-Plex-Token 不对，服务器拒绝了登录")
		}
		return Session{}, err
	}
	mc := raw.MediaContainer
	if strings.TrimSpace(mc.MachineID) == "" {
		return Session{}, errors.New("无法识别 Plex 服务器，请确认地址和端口（默认 32400）")
	}
	name := strings.TrimSpace(mc.FriendlyName)
	if name == "" {
		if u, err := url.Parse(c.base); err == nil {
			name = u.Host
		}
	}
	// Confirm the token can actually read the library list; some
	// tokens authenticate to /identity but belong to another server.
	if _, err := plexLibraries(ctx, probe); err != nil {
		if errors.Is(err, ErrUnauthorized) {
			return Session{}, errors.New("X-Plex-Token 不对，服务器拒绝了登录")
		}
		return Session{}, err
	}
	return Session{
		BaseURL: c.base, Product: ProductPlex, ServerName: name,
		UserID: "plex", Username: "Plex Token", AccessToken: token,
		ServerID: strings.TrimSpace(mc.MachineID), DeviceID: deviceID,
	}, nil
}

func plexGet(ctx context.Context, s Session, path string, query url.Values) (plexContainer, error) {
	c, err := sessionClient(s)
	if err != nil {
		return plexContainer{}, err
	}
	var raw plexContainer
	if err := c.do(ctx, s, http.MethodGet, path, query, nil, &raw); err != nil {
		return plexContainer{}, err
	}
	return raw, nil
}

// plexImageURL makes a server-relative thumb/art path absolute. It
// never carries the token; Artwork adds the header.
func plexImageURL(base, key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	if strings.HasPrefix(key, "http://") || strings.HasPrefix(key, "https://") {
		return key
	}
	return base + "/" + strings.TrimLeft(key, "/")
}

func plexMapItem(base string, m plexMetadata) (Item, bool) {
	it := Item{
		ID:                strings.TrimSpace(m.RatingKey),
		Name:              strings.TrimSpace(m.Title),
		IndexNumber:       m.Index,
		ParentIndexNumber: m.ParentIndex,
		SeriesName:        strings.TrimSpace(m.GrandparentTitle),
		SeriesID:          strings.TrimSpace(m.GrandparentRatingKey),
	}
	if it.ID == "" || it.Name == "" {
		return Item{}, false
	}
	if m.Year > 0 {
		it.Year = strconv.Itoa(m.Year)
	}
	switch m.Type {
	case "movie":
		it.Type, it.Playable = "Movie", true
	case "episode":
		it.Type, it.Playable = "Episode", true
	case "show":
		it.Type, it.Folder = "Series", true
		it.SeriesID, it.SeriesName = it.ID, it.Name
	case "season":
		it.Type, it.Folder = "Season", true
		it.SeriesID = strings.TrimSpace(m.ParentRatingKey)
	default:
		return Item{}, false
	}
	thumb := m.Thumb
	if thumb == "" {
		thumb = m.ParentThumb
	}
	if thumb == "" {
		thumb = m.GrandparentThumb
	}
	it.ImageURL = plexImageURL(base, thumb)
	it.Overview = strings.TrimSpace(m.Summary)
	it.Rating = m.Rating
	if it.Rating == 0 {
		it.Rating = m.AudienceRating
	}
	for _, g := range m.Genre {
		if tag := strings.TrimSpace(g.Tag); tag != "" {
			it.Genres = append(it.Genres, tag)
		}
	}
	it.BackdropURL = plexImageURL(base, m.Art)
	it.PlayCount = m.ViewCount
	return it, true
}

func plexMapItems(base string, list []plexMetadata) []Item {
	var out []Item
	for _, m := range list {
		if it, ok := plexMapItem(base, m); ok {
			out = append(out, it)
		}
	}
	return out
}

func plexLibraries(ctx context.Context, s Session) ([]Item, error) {
	raw, err := plexGet(ctx, s, "/library/sections", nil)
	if err != nil {
		return nil, err
	}
	var out []Item
	for _, dir := range raw.MediaContainer.Directory {
		// Video libraries only; music/photo libraries have nothing
		// this player can show.
		if dir.Type != "movie" && dir.Type != "show" {
			continue
		}
		key := strings.TrimSpace(dir.Key)
		if key == "" {
			continue
		}
		thumb := dir.Thumb
		if thumb == "" {
			thumb = dir.Art
		}
		out = append(out, Item{
			ID: plexLibraryPrefix + key, Name: strings.TrimSpace(dir.Title),
			Type: "CollectionFolder", CollectionType: dir.Type, Folder: true,
			ImageURL: plexImageURL(s.BaseURL, thumb),
		})
	}
	return out, nil
}

// plexCounts sums each video section's totalSize by section type.
func plexCounts(ctx context.Context, s Session) (Counts, error) {
	raw, err := plexGet(ctx, s, "/library/sections", nil)
	if err != nil {
		return Counts{}, err
	}
	var counts Counts
	for _, dir := range raw.MediaContainer.Directory {
		if dir.Type != "movie" && dir.Type != "show" {
			continue
		}
		key := strings.TrimSpace(dir.Key)
		if key == "" {
			continue
		}
		page, err := plexGet(ctx, s, "/library/sections/"+url.PathEscape(key)+"/all", plexContainerQuery(0, 1))
		if err != nil {
			return Counts{}, err
		}
		total := page.MediaContainer.TotalSize
		if total == 0 {
			total = page.MediaContainer.Size
		}
		if dir.Type == "movie" {
			counts.Movies += total
		} else {
			counts.Series += total
		}
	}
	return counts, nil
}

func plexContainerQuery(start, limit int) url.Values {
	return url.Values{
		"X-Plex-Container-Start": {strconv.Itoa(start)},
		"X-Plex-Container-Size":  {strconv.Itoa(limit)},
	}
}

// plexPage maps one container response into a Page. totalSize is
// the server-side total when paging; size is this page's count.
func plexPage(s Session, raw plexContainer, start int) Page {
	items := plexMapItems(s.BaseURL, raw.MediaContainer.Metadata)
	total := raw.MediaContainer.TotalSize
	count := raw.MediaContainer.Size
	if count == 0 {
		count = len(raw.MediaContainer.Metadata)
	}
	if total == 0 {
		total = start + count
	}
	page := Page{Items: items, Total: total}
	if count > 0 && start+count < total {
		page.Next = start + count
	}
	return page
}

func plexChildren(ctx context.Context, s Session, parentID string, start, limit int) (Page, error) {
	if limit <= 0 || limit > 200 {
		limit = 48
	}
	if start < 0 {
		start = 0
	}
	q := plexContainerQuery(start, limit)
	var path string
	if key, ok := strings.CutPrefix(parentID, plexLibraryPrefix); ok {
		path = "/library/sections/" + url.PathEscape(key) + "/all"
		q.Set("sort", "titleSort:asc")
	} else {
		if strings.TrimSpace(parentID) == "" {
			return Page{}, ErrNotVideo
		}
		path = "/library/metadata/" + url.PathEscape(parentID) + "/children"
	}
	raw, err := plexGet(ctx, s, path, q)
	if err != nil {
		return Page{}, err
	}
	return plexPage(s, raw, start), nil
}

func plexLatest(ctx context.Context, s Session, parentID string, limit int) ([]Item, error) {
	key, ok := strings.CutPrefix(parentID, plexLibraryPrefix)
	if !ok {
		return nil, ErrNotVideo
	}
	if limit <= 0 || limit > 100 {
		limit = 16
	}
	raw, err := plexGet(ctx, s,
		"/library/sections/"+url.PathEscape(key)+"/recentlyAdded",
		plexContainerQuery(0, limit))
	if err != nil {
		return nil, err
	}
	return plexMapItems(s.BaseURL, raw.MediaContainer.Metadata), nil
}

// plexPopular merges every movie/show section sorted by viewCount
// descending (Plex's play count) into one hottest-first list of
// movies and series only — no episodes in the home carousel.
func plexPopular(ctx context.Context, s Session, limit int) ([]Item, error) {
	if limit <= 0 || limit > 100 {
		limit = 16
	}
	libs, err := plexLibraries(ctx, s)
	if err != nil {
		return nil, err
	}
	var out []Item
	seen := map[string]bool{}
	for _, lib := range libs {
		key, ok := strings.CutPrefix(lib.ID, plexLibraryPrefix)
		if !ok {
			continue
		}
		q := plexContainerQuery(0, limit)
		q.Set("sort", "viewCount:desc")
		raw, err := plexGet(ctx, s, "/library/sections/"+url.PathEscape(key)+"/all", q)
		if err != nil {
			return nil, err
		}
		for _, it := range plexMapItems(s.BaseURL, raw.MediaContainer.Metadata) {
			if (it.Type != "Movie" && it.Type != "Series") || seen[it.ID] {
				continue
			}
			seen[it.ID] = true
			out = append(out, it)
		}
	}
	slices.SortStableFunc(out, func(a, b Item) int { return b.PlayCount - a.PlayCount })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func plexSearch(ctx context.Context, s Session, term string, limit int) ([]Item, error) {
	term = strings.TrimSpace(term)
	if term == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 60
	}
	q := url.Values{"query": {term}, "limit": {strconv.Itoa(limit)}}
	raw, err := plexGet(ctx, s, "/hubs/search", q)
	if err != nil {
		var status httpStatusError
		if errors.As(err, &status) && status.code == http.StatusNotFound {
			// Older PMS without hubs search.
			raw, err = plexGet(ctx, s, "/search", q)
		}
		if err != nil {
			return nil, err
		}
	}
	var out []Item
	seen := map[string]bool{}
	add := func(list []plexMetadata) {
		for _, it := range plexMapItems(s.BaseURL, list) {
			if seen[it.ID] || len(out) >= limit {
				continue
			}
			seen[it.ID] = true
			out = append(out, it)
		}
	}
	add(raw.MediaContainer.Metadata)
	for _, hub := range raw.MediaContainer.Hub {
		add(hub.Metadata)
	}
	return out, nil
}

func plexMetadataByID(ctx context.Context, s Session, itemID string) (plexMetadata, error) {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" || strings.HasPrefix(itemID, plexLibraryPrefix) {
		return plexMetadata{}, ErrNotVideo
	}
	raw, err := plexGet(ctx, s, "/library/metadata/"+url.PathEscape(itemID), nil)
	if err != nil {
		var status httpStatusError
		if errors.As(err, &status) && status.code == http.StatusNotFound {
			return plexMetadata{}, ErrNotVideo
		}
		return plexMetadata{}, err
	}
	if len(raw.MediaContainer.Metadata) == 0 {
		return plexMetadata{}, ErrNotVideo
	}
	return raw.MediaContainer.Metadata[0], nil
}

func plexItemDetail(ctx context.Context, s Session, itemID string) (Detail, error) {
	m, err := plexMetadataByID(ctx, s, itemID)
	if err != nil {
		return Detail{}, err
	}
	item, ok := plexMapItem(s.BaseURL, m)
	if !ok {
		return Detail{}, ErrNotVideo
	}
	d := Detail{Item: item, Overview: strings.TrimSpace(m.Summary), Rating: m.Rating, ResumeSeconds: float64(m.ViewOffset) / 1000}
	if d.Rating == 0 {
		d.Rating = m.AudienceRating
	}
	for _, g := range m.Genre {
		if tag := strings.TrimSpace(g.Tag); tag != "" {
			d.Genres = append(d.Genres, tag)
		}
	}
	for _, p := range m.Director {
		if name := strings.TrimSpace(p.Tag); name != "" {
			d.People = append(d.People, Person{Name: name, Type: "Director"})
		}
	}
	for _, p := range m.Role {
		if name := strings.TrimSpace(p.Tag); name != "" {
			d.People = append(d.People, Person{Name: name, Role: strings.TrimSpace(p.Role), Type: "Actor"})
		}
	}
	if m.Duration > 0 {
		d.RuntimeMinutes = int(m.Duration / 60000)
	}
	d.PosterURL = plexImageURL(s.BaseURL, m.Thumb)
	if d.PosterURL == "" {
		d.PosterURL = item.ImageURL
	}
	d.BackdropURL = plexImageURL(s.BaseURL, m.Art)
	return d, nil
}

func plexSeriesEpisodes(ctx context.Context, s Session, seriesID string) ([]Item, error) {
	seriesID = strings.TrimSpace(seriesID)
	if seriesID == "" || strings.HasPrefix(seriesID, plexLibraryPrefix) {
		return nil, ErrNotVideo
	}
	const pageSize = 200
	var out []Item
	seen := map[string]bool{}
	for start := 0; ; {
		raw, err := plexGet(ctx, s,
			"/library/metadata/"+url.PathEscape(seriesID)+"/allLeaves",
			plexContainerQuery(start, pageSize))
		if err != nil {
			return nil, err
		}
		count := raw.MediaContainer.Size
		if count == 0 {
			count = len(raw.MediaContainer.Metadata)
		}
		for _, it := range plexMapItems(s.BaseURL, raw.MediaContainer.Metadata) {
			if it.Type != "Episode" || seen[it.ID] {
				continue
			}
			seen[it.ID] = true
			out = append(out, it)
		}
		start += count
		total := raw.MediaContainer.TotalSize
		if count == 0 || (total > 0 && start >= total) || (total == 0 && count < pageSize) {
			break
		}
	}
	// allLeaves is already season/episode ordered; keep server order.
	return out, nil
}

// plexPlayback resolves direct play of the first media part. The
// part key path carries no token; AuthHeaders supplies it to the
// loopback proxy only.
func plexPlayback(ctx context.Context, s Session, itemID string) (Playback, error) {
	m, err := plexMetadataByID(ctx, s, itemID)
	if err != nil {
		return Playback{}, err
	}
	item, ok := plexMapItem(s.BaseURL, m)
	if !ok || !item.Playable {
		return Playback{}, ErrNotVideo
	}
	for _, media := range m.Media {
		for _, part := range media.Part {
			key := strings.TrimSpace(part.Key)
			if key == "" {
				continue
			}
			if !strings.HasPrefix(key, "/") {
				key = "/" + key
			}
			container := strings.TrimSpace(part.Container)
			if container == "" {
				container = strings.TrimSpace(media.Container)
			}
			play := Playback{
				URL:           s.BaseURL + key,
				Headers:       AuthHeaders(s),
				Container:     container,
				MediaSourceID: strconv.Itoa(part.ID),
				Item:          item,
				AudioIndex:    -1,
			}
			for _, st := range part.Stream {
				track, ok := plexStreamTrack(st)
				if ok {
					play.Tracks = append(play.Tracks, track)
				}
			}
			return play, nil
		}
	}
	return Playback{}, fmt.Errorf("%w（Plex 没有返回可直放的文件）", ErrNoPlayableSource)
}

func plexStreamTrack(st plexStream) (StreamTrack, bool) {
	var kind string
	switch st.StreamType {
	case 2:
		kind = "audio"
	case 3:
		kind = "subtitle"
	default:
		return StreamTrack{}, false
	}
	title := strings.TrimSpace(st.DisplayTitle)
	if title == "" {
		title = strings.TrimSpace(st.Title)
	}
	track := StreamTrack{
		Index: st.ID, Kind: kind, Title: title,
		Language: strings.TrimSpace(st.Language),
		Codec:    strings.TrimSpace(st.Codec),
		Default:  st.Default, Forced: st.Forced,
	}
	// External subtitle files (st.Key) are deliberately not exposed
	// as DeliveryURL: that URL is handed to the player as-is, and a
	// Plex subtitle fetch needs the token header, which must not be
	// embedded in a player URL. Embedded subtitles still work
	// through the player's own track list on direct play.
	return track, true
}
