package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	posterDiskAge        = 7 * 24 * time.Hour
	posterDiskMaxBytes   = 128 << 20
	posterDiskMaxEntries = 512
)

func (p *posterCache) posterDiskPath(rawURL string) string {
	if p.diskDir == "" {
		return ""
	}
	hash := sha256.Sum256([]byte(rawURL))
	return filepath.Join(p.diskDir, hex.EncodeToString(hash[:])+".poster")
}

// A cache file's modification time is its freshness deadline.
func readPosterFile(path string, limit int) []byte {
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > int64(limit) || !time.Now().Before(info.ModTime()) {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil || len(data) > limit {
		return nil
	}
	return data
}

func posterExpiry(headers http.Header, now time.Time) time.Time {
	expires := now.Add(posterDiskAge)
	if date, err := http.ParseTime(headers.Get("Expires")); err == nil && date.Before(expires) {
		expires = date
	}
	for directive := range strings.SplitSeq(strings.Join(headers.Values("Cache-Control"), ","), ",") {
		name, value, _ := strings.Cut(strings.TrimSpace(strings.ToLower(directive)), "=")
		switch strings.TrimSpace(name) {
		case "no-store", "no-cache":
			return time.Time{}
		case "max-age":
			if seconds, err := strconv.ParseInt(strings.Trim(value, " \""), 10, 64); err == nil && seconds >= 0 {
				age, _ := strconv.ParseInt(headers.Get("Age"), 10, 64)
				remaining := min(max(0, seconds-max(0, age)), int64(posterDiskAge/time.Second))
				expires = now.Add(time.Duration(remaining) * time.Second)
			}
		}
	}
	if !expires.After(now) {
		return time.Time{}
	}
	return expires
}

func (p *posterCache) savePosterFile(path string, data []byte, expires time.Time) {
	p.diskMu.Lock()
	defer p.diskMu.Unlock()
	if err := os.MkdirAll(p.diskDir, 0700); err != nil {
		return
	}
	f, err := os.CreateTemp(p.diskDir, ".poster-*")
	if err != nil {
		return
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil || os.Chtimes(f.Name(), expires, expires) != nil || os.Rename(f.Name(), path) != nil {
		return
	}
	p.trimPosterFiles()
}

func (p *posterCache) trimPosterFiles() {
	entries, err := os.ReadDir(p.diskDir)
	if err != nil {
		return
	}
	now := time.Now()
	var total int64
	var files []os.FileInfo
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".poster") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if !now.Before(info.ModTime()) && os.Remove(filepath.Join(p.diskDir, info.Name())) == nil {
			continue
		}
		files = append(files, info)
		total += info.Size()
	}
	if len(files) <= posterDiskMaxEntries && total <= posterDiskMaxBytes {
		return
	}
	slices.SortFunc(files, func(a, b os.FileInfo) int { return a.ModTime().Compare(b.ModTime()) })
	count := len(files)
	for _, info := range files {
		if count <= posterDiskMaxEntries && total <= posterDiskMaxBytes {
			break
		}
		if os.Remove(filepath.Join(p.diskDir, info.Name())) == nil {
			count--
			total -= info.Size()
		}
	}
}
