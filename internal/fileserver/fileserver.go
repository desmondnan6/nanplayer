// Package fileserver browses and streams files from user-added
// WebDAV, SMB and FTP servers. It ships no server addresses and no
// credentials: both come from the user's own entries (passwords via
// internal/secrets, never logged). Playback bytes go through the
// loopback proxy handler (ServeFile), which forwards Range requests
// so the player can seek without downloading the whole file.
package fileserver

import (
	"context"
	"errors"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"
)

// Kind identifies a file-server protocol.
type Kind string

const (
	KindWebDAV Kind = "webdav"
	KindSMB    Kind = "smb"
	KindFTP    Kind = "ftp"
)

// DisplayName is the user-facing protocol label.
func (k Kind) DisplayName() string {
	switch k {
	case KindWebDAV:
		return "WebDAV"
	case KindSMB:
		return "SMB"
	case KindFTP:
		return "FTP"
	}
	return ""
}

// Entry is one file or directory. Path is slash-separated and
// relative to the server root ("" is the root itself); it never
// contains credentials.
type Entry struct {
	Name       string
	Path       string
	IsDir      bool
	Size       int64
	ModTime    time.Time
	PosterPath string // same-folder poster image for a video, if any
}

// IsVideo reports whether the name looks like a playable video file.
func (e Entry) IsVideo() bool { return !e.IsDir && IsVideoName(e.Name) }

// IsImage reports whether the name looks like an image file.
func (e Entry) IsImage() bool { return !e.IsDir && IsImageName(e.Name) }

var videoExts = map[string]bool{
	".mp4": true, ".mkv": true, ".avi": true, ".mov": true,
	".wmv": true, ".flv": true, ".webm": true, ".m4v": true,
	".ts": true, ".m2ts": true, ".mpg": true, ".mpeg": true,
	".rmvb": true, ".rm": true, ".3gp": true, ".ogv": true,
	".iso": true,
}

var imageExts = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".webp": true,
	".gif": true, ".bmp": true, ".avif": true,
}

// IsVideoName reports whether a file name has a video extension.
func IsVideoName(name string) bool {
	return videoExts[strings.ToLower(path.Ext(name))]
}

// IsImageName reports whether a file name has an image extension.
func IsImageName(name string) bool {
	return imageExts[strings.ToLower(path.Ext(name))]
}

// ErrUnauthorized reports rejected credentials.
var ErrUnauthorized = errors.New("账号或密码不对，服务器拒绝了登录")

// ErrNotFound reports a missing directory or file.
var ErrNotFound = errors.New("服务器上没有这个目录或文件")

// Client is one connected file server. Implementations are safe for
// concurrent List/ServeFile calls.
type Client interface {
	// List returns the entries of dir ("" = root), directories
	// first, then natural name order, with poster images attached
	// to same-name videos.
	List(ctx context.Context, dir string) ([]Entry, error)
	// ServeFile streams one file to the loopback proxy, honouring
	// the player's Range header.
	ServeFile(w http.ResponseWriter, r *http.Request, filePath string)
	// Fetch reads a whole small file (poster images), capped at limit.
	Fetch(ctx context.Context, filePath string, limit int64) ([]byte, error)
	// Close releases the connection. The client must not be used after.
	Close() error
}

// cleanDir normalizes a relative directory path: no leading/trailing
// slash, no "." or ".." segments.
func cleanDir(dir string) string {
	dir = strings.Trim(strings.ReplaceAll(dir, "\\", "/"), "/")
	if dir == "" || dir == "." {
		return ""
	}
	parts := strings.Split(dir, "/")
	out := parts[:0]
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, "/")
}

// joinPath joins a directory and a child name into an Entry path.
func joinPath(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// sortEntries orders directories first, then natural (number-aware)
// name order, and attaches same-folder posters to videos: a video
// "movie.mkv" takes "movie.jpg" (or -poster/fanart variants), and a
// folder-level poster.jpg/cover.jpg/folder.jpg applies to videos
// without their own.
func sortEntries(entries []Entry) []Entry {
	images := map[string]string{} // lower base name -> path
	var folderPoster string
	for _, e := range entries {
		if !e.IsImage() {
			continue
		}
		base := strings.ToLower(strings.TrimSuffix(e.Name, path.Ext(e.Name)))
		if _, ok := images[base]; !ok {
			images[base] = e.Path
		}
		switch base {
		case "poster", "cover", "folder", "fanart":
			if folderPoster == "" {
				folderPoster = e.Path
			}
		}
	}
	for i := range entries {
		if !entries[i].IsVideo() {
			continue
		}
		base := strings.ToLower(strings.TrimSuffix(entries[i].Name, path.Ext(entries[i].Name)))
		for _, cand := range []string{base, base + "-poster", base + ".poster", base + "-fanart"} {
			if p, ok := images[cand]; ok {
				entries[i].PosterPath = p
				break
			}
		}
		if entries[i].PosterPath == "" {
			entries[i].PosterPath = folderPoster
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return naturalLess(strings.ToLower(entries[i].Name), strings.ToLower(entries[j].Name))
	})
	return entries
}

// naturalLess compares strings with embedded numbers compared
// numerically ("ep2" < "ep10").
func naturalLess(a, b string) bool {
	ai, bi := 0, 0
	for ai < len(a) && bi < len(b) {
		ac, bc := a[ai], b[bi]
		if isDigit(ac) && isDigit(bc) {
			aj, bj := ai, bi
			for aj < len(a) && isDigit(a[aj]) {
				aj++
			}
			for bj < len(b) && isDigit(b[bj]) {
				bj++
			}
			an := strings.TrimLeft(a[ai:aj], "0")
			bn := strings.TrimLeft(b[bi:bj], "0")
			if len(an) != len(bn) {
				return len(an) < len(bn)
			}
			if an != bn {
				return an < bn
			}
			ai, bi = aj, bj
			continue
		}
		if ac != bc {
			return ac < bc
		}
		ai++
		bi++
	}
	return len(a)-ai < len(b)-bi
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
