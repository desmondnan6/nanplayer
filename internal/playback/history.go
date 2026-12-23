package playback

import (
	"context"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/library"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

// historySaveGap throttles progress writes, mirroring the desktop's
// historySaveGap disk-flush cadence.
const historySaveGap = 15 * time.Second

func (s *Service) SiteEpisodePosition(configID int64, siteKey, videoID, line, episode string) float64 {
	if s.store == nil {
		return 0
	}
	position, err := s.store.SiteEpisodePosition(configID, siteKey, videoID, line, episode)
	if err != nil {
		logging.Warn(context.Background(), "episode progress read failed", logging.Err(err))
	}
	return position
}

// HistoryRef identifies the playing title for history recording
// (schema-v1 §2.4). It never carries a media URL: resume
// re-asks the source, exactly like the desktop.
type HistoryRef struct {
	ServerID     string // set for media server playback
	MediaProduct mediaserver.Product
	UserID       string
	SeriesID     string
	ConfigID     int64
	Entry        library.Entry
	VideoID      string
	Name         string // title name
	Pic          string
	Line         string
	Episode      string // episode name
}

// Recorder writes watch history for one playing episode. Progress
// reaches the store at most once per historySaveGap; Finish flushes.
// A failed write only logs a Warn — recording must never block
// playback.
type Recorder struct {
	svc *Service
	ref HistoryRef

	now func() time.Time

	mu        sync.Mutex
	last      time.Time
	pos       float64
	dur       float64
	thumbnail []byte
}

// RecordStart writes the history row for a playback that just
// started, at the given start position (the resume point, 0 for a
// fresh start), and returns the Recorder for progress updates.
// Playing a title also un-hides it from continue-watching, matching
// the desktop's reveal-on-play.
func (s *Service) RecordStart(ref HistoryRef, position float64) *Recorder {
	r := &Recorder{svc: s, ref: ref, now: time.Now, pos: position}
	if ref.ServerID == "" {
		r.save(position, 0)
	}
	return r
}

// Progress notes the current position; it reaches the store at most
// once per historySaveGap. ended marks natural completion: the
// position is recorded as the duration, like the desktop.
func (r *Recorder) Progress(position, duration float64, ended bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.skipEmptyMediaPosition(position, duration, ended) {
		return
	}
	r.note(position, duration, ended)
	if r.now().Sub(r.last) >= historySaveGap {
		r.saveLocked()
	}
}

// Finish flushes the final position (leaving the player, switching
// episode). Safe to call more than once.
func (r *Recorder) Finish(position, duration float64, ended bool) {
	r.FinishWithThumbnail(position, duration, ended, nil)
}

// FinishWithThumbnail stores the frame alongside the final position of this episode.
func (r *Recorder) FinishWithThumbnail(position, duration float64, ended bool, thumbnail []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.skipEmptyMediaPosition(position, duration, ended) {
		return
	}
	r.note(position, duration, ended)
	if len(thumbnail) > 0 && len(thumbnail) <= 128<<10 {
		r.thumbnail = thumbnail
	}
	r.saveLocked()
}

func (r *Recorder) skipEmptyMediaPosition(position, duration float64, ended bool) bool {
	return r.ref.ServerID != "" && position <= 0 && !ended &&
		(duration <= 0 || r.pos <= 0 && r.last.IsZero())
}

// Finished reports whether the last noted position counts as watched
// (position >= duration-store.HistoryEndSlackSeconds).
func (r *Recorder) Finished() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dur > 0 && r.pos >= r.dur-store.HistoryEndSlackSeconds
}

func (r *Recorder) note(position, duration float64, ended bool) {
	if ended && duration > 0 {
		position = duration
	}
	r.pos, r.dur = position, duration
}

func (r *Recorder) save(position, duration float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.note(position, duration, false)
	r.saveLocked()
}

func (r *Recorder) saveLocked() {
	if r.svc == nil || r.svc.store == nil {
		return
	}
	entryKey := ""
	if r.ref.Entry.Config != nil {
		entryKey = r.ref.Entry.Key()
	}
	h := store.History{
		Kind:      store.HistoryKindSite,
		Name:      r.ref.Name,
		Pic:       r.ref.Pic,
		Thumbnail: r.thumbnail,
		ConfigID:  r.ref.ConfigID,
		SiteKey:   r.ref.Entry.Site.Key,
		EntryKey:  entryKey,
		VideoID:   r.ref.VideoID,
		Line:      r.ref.Line,
		Episode:   r.ref.Episode,
		Position:  r.pos,
		Duration:  r.dur,
		Origin:    r.ref.Entry.Label(),
	}
	if r.ref.ServerID != "" {
		h.Kind = store.HistoryKindMedia
		h.SiteKey, h.MediaUser, h.EntryKey = r.ref.MediaProduct.StorageServerID(r.ref.ServerID), r.ref.UserID, r.ref.SeriesID
		h.Origin = r.ref.MediaProduct.DisplayName()
	}
	if err := r.svc.store.SaveHistory(h); err != nil {
		logging.Warn(context.Background(), "history write failed", logging.Err(err))
		return
	}
	r.last = r.now()
}
