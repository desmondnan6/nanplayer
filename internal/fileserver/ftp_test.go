package fileserver

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeFTP is a minimal in-process FTP server fixture (loopback only,
// fixture credentials, no real server). It speaks USER/PASS, FEAT
// (MLST + REST STREAM), TYPE, EPSV, MLSD, SIZE, REST and RETR over
// an in-memory tree: /ep2.mkv + /ep2.jpg + /ep10.mkv and /电影/.
type fakeFTP struct {
	ln     net.Listener
	video  []byte
	mu     sync.Mutex
	restAt []int64
	wg     sync.WaitGroup
}

func startFakeFTP(t *testing.T) *fakeFTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeFTP{ln: ln, video: []byte("0123456789abcdef")}
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			f.wg.Add(1)
			go func() {
				defer f.wg.Done()
				f.serve(conn)
			}()
		}
	}()
	t.Cleanup(func() { ln.Close(); f.wg.Wait() })
	return f
}

func (f *fakeFTP) addr() (string, int) {
	host, port, _ := net.SplitHostPort(f.ln.Addr().String())
	n, _ := strconv.Atoi(port)
	return host, n
}

func (f *fakeFTP) serve(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	reply := func(format string, args ...any) {
		fmt.Fprintf(conn, format+"\r\n", args...)
	}
	reply("220 fake ftp ready")
	var dataLn net.Listener
	var rest int64
	user := ""
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		cmd, arg, _ := strings.Cut(line, " ")
		switch strings.ToUpper(cmd) {
		case "USER":
			user = arg
			reply("331 password required")
		case "PASS":
			if user == "fixture-user" && arg == "fixture-pass" || user == "anonymous" {
				reply("230 logged in")
			} else {
				reply("530 login incorrect")
			}
		case "OPTS":
			reply("200 ok")
		case "FEAT":
			reply("211-Features:")
			reply(" MLST type*;size*;modify*;")
			reply(" REST STREAM")
			reply("211 End")
		case "TYPE":
			reply("200 binary")
		case "EPSV":
			if dataLn != nil {
				dataLn.Close()
			}
			dataLn, err = net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				reply("425 cannot open data")
				continue
			}
			_, port, _ := net.SplitHostPort(dataLn.Addr().String())
			reply("229 Entering Extended Passive Mode (|||%s|)", port)
		case "MLSD", "LIST", "RETR":
			if dataLn == nil {
				reply("425 no data connection")
				continue
			}
			reply("150 opening data")
			data, err := dataLn.Accept()
			dataLn.Close()
			dataLn = nil
			if err != nil {
				reply("425 data failed")
				continue
			}
			switch strings.ToUpper(cmd) {
			case "MLSD":
				if arg == "电影" {
					fmt.Fprint(data, "type=file;size=16;modify=20250101000000; 内.mkv\r\n")
				} else {
					fmt.Fprint(data, "type=cdir;modify=20250101000000; .\r\n")
					fmt.Fprint(data, "type=dir;modify=20250101000000; 电影\r\n")
					fmt.Fprint(data, "type=file;size=16;modify=20250101000000; ep10.mkv\r\n")
					fmt.Fprint(data, "type=file;size=16;modify=20250101000000; ep2.mkv\r\n")
					fmt.Fprint(data, "type=file;size=4;modify=20250101000000; ep2.jpg\r\n")
				}
			case "RETR":
				body := f.video
				if arg == "ep2.jpg" {
					body = []byte("jpeg")
				}
				if rest > 0 && rest < int64(len(body)) {
					body = body[rest:]
				}
				data.Write(body)
			}
			data.Close()
			reply("226 done")
			rest = 0
		case "SIZE":
			if arg == "ep2.mkv" || arg == "ep10.mkv" {
				reply("213 16")
			} else if arg == "ep2.jpg" {
				reply("213 4")
			} else {
				reply("550 no such file")
			}
		case "REST":
			rest, _ = strconv.ParseInt(arg, 10, 64)
			f.mu.Lock()
			f.restAt = append(f.restAt, rest)
			f.mu.Unlock()
			reply("350 restart ok")
		case "QUIT":
			reply("221 bye")
			return
		default:
			reply("502 not implemented")
		}
	}
}

func TestFTPListRangeAndFetch(t *testing.T) {
	f := startFakeFTP(t)
	host, port := f.addr()
	client, err := NewFTP(FTPConfig{
		Host: host, Port: port, Username: "fixture-user", Password: "fixture-pass",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	entries, err := client.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 {
		t.Fatalf("entries = %+v, want 4", entries)
	}
	if !entries[0].IsDir || entries[0].Name != "电影" {
		t.Errorf("first entry = %+v, want 电影 dir", entries[0])
	}
	var ep2 *Entry
	for i := range entries {
		if entries[i].Name == "ep2.mkv" {
			ep2 = &entries[i]
		}
	}
	if ep2 == nil || ep2.PosterPath != "ep2.jpg" || ep2.Size != 16 {
		t.Fatalf("ep2 = %+v, want poster ep2.jpg size 16", ep2)
	}
	inner, err := client.List(context.Background(), "电影")
	if err != nil || len(inner) != 1 || inner[0].Path != "电影/内.mkv" {
		t.Fatalf("inner = %+v, %v", inner, err)
	}
	// Range playback goes through REST, not a full re-download.
	req := httptest.NewRequest(http.MethodGet, "/s/x/ep2.mkv", nil)
	req.Header.Set("Range", "bytes=4-7")
	rec := httptest.NewRecorder()
	client.ServeFile(rec, req, "ep2.mkv")
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "4567" {
		t.Errorf("range = %d %q, want 206 4567", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Range"); got != "bytes 4-7/16" {
		t.Errorf("Content-Range = %q", got)
	}
	f.mu.Lock()
	restAt := append([]int64(nil), f.restAt...)
	f.mu.Unlock()
	if len(restAt) != 1 || restAt[0] != 4 {
		t.Errorf("REST offsets = %v, want [4]", restAt)
	}
	// Suffix range and unsatisfiable range.
	req = httptest.NewRequest(http.MethodGet, "/s/x/ep2.mkv", nil)
	req.Header.Set("Range", "bytes=-4")
	rec = httptest.NewRecorder()
	client.ServeFile(rec, req, "ep2.mkv")
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "cdef" {
		t.Errorf("suffix range = %d %q, want 206 cdef", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/s/x/ep2.mkv", nil)
	req.Header.Set("Range", "bytes=99-")
	rec = httptest.NewRecorder()
	client.ServeFile(rec, req, "ep2.mkv")
	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Errorf("unsatisfiable = %d, want 416", rec.Code)
	}
	// Poster fetch on the shared connection.
	data, err := client.Fetch(context.Background(), "ep2.jpg", 1<<20)
	if err != nil || string(data) != "jpeg" {
		t.Errorf("fetch = %q, %v", data, err)
	}
}

func TestFTPBadLoginAndValidation(t *testing.T) {
	f := startFakeFTP(t)
	host, port := f.addr()
	client, err := NewFTP(FTPConfig{Host: host, Port: port, Username: "fixture-user", Password: "wrong"})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.List(context.Background(), ""); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("bad login err = %v, want ErrUnauthorized", err)
	}
	if _, err := NewFTP(FTPConfig{Host: "example.com", Port: 70000}); err == nil {
		t.Error("port 70000 accepted")
	}
	// Pasted ftp:// address with a starting directory.
	c2, err := NewFTP(FTPConfig{Host: "ftp://example.com:2121/media"})
	if err != nil {
		t.Fatal(err)
	}
	fc := c2.(*ftpClient)
	if fc.cfg.Host != "example.com" || fc.cfg.Port != 2121 || fc.cfg.Root != "media" {
		t.Errorf("pasted address parsed as %+v", fc.cfg)
	}
}

func TestParseLISTLine(t *testing.T) {
	cases := []struct {
		line string
		name string
		dir  bool
		size int64
	}{
		{"-rw-r--r-- 1 user group 1234 Jan  2  2025 my movie.mkv", "my movie.mkv", false, 1234},
		{"drwxr-xr-x 2 user group 4096 Dec 31 23:59 电影 文件夹", "电影 文件夹", true, 4096},
		{"lrwxrwxrwx 1 user group 11 Jan  2  2025 link.mkv -> /elsewhere.mkv", "link.mkv", false, 11},
		{"01-02-25  01:00PM       <DIR>          Shows", "Shows", true, 0},
		{"01-02-25  01:00PM              1234 ep1.mkv", "ep1.mkv", false, 1234},
	}
	for _, c := range cases {
		e, ok := parseLISTLine(c.line)
		if !ok || e.Name != c.name || e.IsDir != c.dir || e.Size != c.size {
			t.Errorf("parseLISTLine(%q) = %+v, %v", c.line, e, ok)
		}
	}
	if _, ok := parseLISTLine("total 42"); ok {
		t.Error("total line parsed as entry")
	}
}

func TestParseByteRange(t *testing.T) {
	cases := []struct {
		header          string
		size            int64
		start, end      int64
		ok, satisfiable bool
	}{
		{"bytes=0-", 16, 0, 15, true, true},
		{"bytes=4-7", 16, 4, 7, true, true},
		{"bytes=-4", 16, 12, 15, true, true},
		{"bytes=16-", 16, 16, -1, true, false},
		{"bytes=0-1,4-5", 16, 0, -1, false, true},
		{"", 16, 0, -1, false, true},
		{"bytes=4-", -1, 4, -1, true, true},
	}
	for _, c := range cases {
		start, end, ok, sat := parseByteRange(c.header, c.size)
		if start != c.start || end != c.end || ok != c.ok || sat != c.satisfiable {
			t.Errorf("parseByteRange(%q,%d) = %d,%d,%v,%v want %d,%d,%v,%v",
				c.header, c.size, start, end, ok, sat, c.start, c.end, c.ok, c.satisfiable)
		}
	}
}
