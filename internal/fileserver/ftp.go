package fileserver

// FTP client, implemented directly on net.Conn instead of pulling a
// third-party FTP library: the protocol subset a player needs is
// small (login, MLSD/LIST, SIZE, REST+RETR, EPSV/PASV), a pure-Go
// stdlib implementation cross-compiles to android/ios with no cgo
// risk, and no new dependency enters go.mod. Plain FTP only: FTPS
// (AUTH TLS) is not supported in this version, so credentials cross
// the wire in clear text exactly as the FTP protocol defines — the
// add-server form says so. Passwords stay in memory (Secrets at
// rest) and are never logged.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// FTPConfig is one user-added FTP server. Root is an optional
// starting directory on the server ("" = login directory). Empty
// Username means anonymous login. Password stays in memory only.
type FTPConfig struct {
	Host     string // host name or IP, no scheme
	Port     int    // 0 = 21
	Root     string
	Username string
	Password string
}

type ftpClient struct {
	cfg FTPConfig
	mu  sync.Mutex
	// Shared control connection for List/Fetch. ServeFile dials its
	// own connection per request so a long stream never blocks
	// browsing or poster fetches, and seeks do not queue behind the
	// previous transfer on one control channel.
	conn *ftpConn
}

// NewFTP validates the address and returns a client. It does not
// connect; call List to test the server and credentials.
func NewFTP(cfg FTPConfig) (Client, error) {
	cfg.Host = strings.TrimSpace(cfg.Host)
	cfg.Root = cleanDir(cfg.Root)
	cfg.Username = strings.TrimSpace(cfg.Username)
	// Tolerate a pasted ftp://host[:port]/path address in the host field.
	if strings.Contains(cfg.Host, "://") {
		rest := strings.SplitN(cfg.Host, "://", 2)[1]
		host, dir, _ := strings.Cut(rest, "/")
		cfg.Host = host
		if cfg.Root == "" {
			cfg.Root = cleanDir(dir)
		}
	}
	if h, p, err := net.SplitHostPort(cfg.Host); err == nil {
		cfg.Host = h
		if cfg.Port == 0 {
			cfg.Port, _ = strconv.Atoi(p)
		}
	}
	if cfg.Host == "" || strings.ContainsAny(cfg.Host, "/\\ ") {
		return nil, errors.New("请填写正确的主机地址")
	}
	if cfg.Port == 0 {
		cfg.Port = 21
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return nil, errors.New("端口不对，请填 1–65535 之间的数字")
	}
	return &ftpClient{cfg: cfg}, nil
}

// ftpConn is one logged-in control connection.
type ftpConn struct {
	conn net.Conn
	r    *bufio.Reader
	mlsd bool // server advertised MLST in FEAT
	rest bool // REST STREAM advertised (assumed when FEAT is absent)
}

const ftpCmdTimeout = 30 * time.Second

// dial opens a control connection and logs in.
func (c *ftpClient) dial(ctx context.Context) (*ftpConn, error) {
	dialer := net.Dialer{Timeout: 15 * time.Second}
	raw, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(c.cfg.Host, strconv.Itoa(c.cfg.Port)))
	if err != nil {
		return nil, fmt.Errorf("连不上服务器：%w", err)
	}
	fc := &ftpConn{conn: raw, r: bufio.NewReader(raw), rest: true}
	if _, _, err := fc.readReply(ctx); err != nil {
		raw.Close()
		return nil, err
	}
	user := c.cfg.Username
	pass := c.cfg.Password
	if user == "" {
		user = "anonymous"
		if pass == "" {
			pass = "anonymous@example.com"
		}
	}
	code, _, err := fc.cmd(ctx, "USER "+user)
	if err != nil {
		raw.Close()
		return nil, err
	}
	if code == 331 {
		code, _, err = fc.cmd(ctx, "PASS "+pass)
		if err != nil {
			raw.Close()
			return nil, err
		}
	}
	if code != 230 {
		raw.Close()
		if code == 530 {
			return nil, ErrUnauthorized
		}
		return nil, fmt.Errorf("FTP 登录失败（%d）", code)
	}
	// UTF-8 file names (RFC 2640); harmless if refused.
	_, _, _ = fc.cmd(ctx, "OPTS UTF8 ON")
	if code, text, err := fc.cmd(ctx, "FEAT"); err == nil && code == 211 {
		upper := strings.ToUpper(text)
		fc.mlsd = strings.Contains(upper, "MLST")
		fc.rest = strings.Contains(upper, "REST STREAM")
	}
	if code, _, err := fc.cmd(ctx, "TYPE I"); err != nil || code != 200 {
		raw.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("FTP 服务器拒绝二进制模式（%d）", code)
	}
	return fc, nil
}

// readReply reads one (possibly multi-line) FTP reply and returns
// its code and full text. Server text is never surfaced to the user
// verbatim beyond feature detection, so nothing sensitive can leak
// through it.
func (fc *ftpConn) readReply(ctx context.Context) (int, string, error) {
	deadline := time.Now().Add(ftpCmdTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	fc.conn.SetReadDeadline(deadline)
	defer fc.conn.SetReadDeadline(time.Time{})
	var text strings.Builder
	code := 0
	for {
		line, err := fc.r.ReadString('\n')
		if err != nil {
			if ctx.Err() != nil {
				return 0, "", ctx.Err()
			}
			return 0, "", fmt.Errorf("FTP 连接中断：%w", err)
		}
		text.WriteString(line)
		if len(line) >= 4 && isDigit(line[0]) && isDigit(line[1]) && isDigit(line[2]) {
			n, _ := strconv.Atoi(line[:3])
			if line[3] == ' ' || line[3] == '\r' || line[3] == '\n' {
				return n, text.String(), nil
			}
			if line[3] == '-' && code == 0 {
				code = n
			}
		} else if code != 0 && len(line) >= 4 && line[3] == ' ' {
			// Final line of a multi-line reply whose code we kept.
			if n, err := strconv.Atoi(line[:3]); err == nil && n == code {
				return code, text.String(), nil
			}
		}
	}
}

// cmd sends one command and reads its reply. The command itself is
// never logged (it may carry the password).
func (fc *ftpConn) cmd(ctx context.Context, command string) (int, string, error) {
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	fc.conn.SetWriteDeadline(time.Now().Add(ftpCmdTimeout))
	_, err := io.WriteString(fc.conn, command+"\r\n")
	fc.conn.SetWriteDeadline(time.Time{})
	if err != nil {
		return 0, "", fmt.Errorf("FTP 连接中断：%w", err)
	}
	return fc.readReply(ctx)
}

func (fc *ftpConn) close() {
	if fc.conn != nil {
		fc.conn.Close()
		fc.conn = nil
	}
}

// dataConn opens a passive data connection (EPSV first, PASV
// fallback). The caller issues the transfer command afterwards.
func (fc *ftpConn) dataConn(ctx context.Context) (net.Conn, error) {
	host, _, err := net.SplitHostPort(fc.conn.RemoteAddr().String())
	if err != nil {
		host = fc.conn.RemoteAddr().String()
	}
	dialer := net.Dialer{Timeout: 15 * time.Second}
	if code, text, err := fc.cmd(ctx, "EPSV"); err == nil && code == 229 {
		if port, ok := parseEPSV(text); ok {
			conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
			if err == nil {
				return conn, nil
			}
		}
	}
	code, text, err := fc.cmd(ctx, "PASV")
	if err != nil {
		return nil, err
	}
	if code != 227 {
		return nil, fmt.Errorf("FTP 服务器拒绝被动模式（%d），当前版本不支持主动模式", code)
	}
	ip, port, ok := parsePASV(text)
	if !ok {
		return nil, errors.New("无法解析 FTP 被动模式地址")
	}
	// Servers behind NAT often advertise an unreachable private
	// address; the control connection's host is the reachable one.
	// Only trust the advertised IP when it matches the control host
	// family-wise public route — simplest reliable rule used by
	// other players: always dial the control host.
	_ = ip
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, fmt.Errorf("连不上 FTP 数据端口：%w", err)
	}
	return conn, nil
}

// parseEPSV extracts the port from a 229 reply: (|||port|).
func parseEPSV(text string) (int, bool) {
	start := strings.Index(text, "(")
	end := strings.Index(text, ")")
	if start < 0 || end <= start {
		return 0, false
	}
	parts := strings.Split(text[start+1:end], "|")
	if len(parts) < 4 {
		return 0, false
	}
	port, err := strconv.Atoi(parts[3])
	if err != nil || port < 1 || port > 65535 {
		return 0, false
	}
	return port, true
}

// parsePASV extracts ip and port from a 227 reply: (h1,h2,h3,h4,p1,p2).
func parsePASV(text string) (string, int, bool) {
	start := strings.Index(text, "(")
	end := strings.Index(text, ")")
	if start < 0 || end <= start {
		return "", 0, false
	}
	parts := strings.Split(text[start+1:end], ",")
	if len(parts) != 6 {
		return "", 0, false
	}
	nums := make([]int, 6)
	for i, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil || n < 0 || n > 255 {
			return "", 0, false
		}
		nums[i] = n
	}
	return fmt.Sprintf("%d.%d.%d.%d", nums[0], nums[1], nums[2], nums[3]),
		nums[4]*256 + nums[5], true
}

// remotePath maps an entry path onto the server path under Root.
func (c *ftpClient) remotePath(p string) string {
	p = cleanDir(p)
	switch {
	case c.cfg.Root == "":
		if p == "" {
			return "."
		}
		return p
	case p == "":
		return c.cfg.Root
	default:
		return c.cfg.Root + "/" + p
	}
}

// shared returns the browsing connection, dialing on first use. A
// failed dial is not cached.
func (c *ftpClient) shared(ctx context.Context) (*ftpConn, error) {
	if c.conn != nil {
		return c.conn, nil
	}
	fc, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	c.conn = fc
	return fc, nil
}

func (c *ftpClient) reset() {
	if c.conn != nil {
		c.conn.close()
		c.conn = nil
	}
}

func (c *ftpClient) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reset()
	return nil
}

func (c *ftpClient) List(ctx context.Context, dir string) ([]Entry, error) {
	dir = cleanDir(dir)
	c.mu.Lock()
	defer c.mu.Unlock()
	fc, err := c.shared(ctx)
	if err != nil {
		return nil, err
	}
	entries, err := fc.list(ctx, c.remotePath(dir), dir)
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrUnauthorized) {
			return nil, err
		}
		// Stale connection (server idle timeout is common): redial once.
		c.reset()
		fc, err = c.shared(ctx)
		if err != nil {
			return nil, err
		}
		entries, err = fc.list(ctx, c.remotePath(dir), dir)
		if err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrUnauthorized) {
			c.reset()
		}
	}
	return entries, err
}

// list runs MLSD when advertised, LIST otherwise.
func (fc *ftpConn) list(ctx context.Context, remote, dir string) ([]Entry, error) {
	verb := "LIST"
	if fc.mlsd {
		verb = "MLSD"
	}
	data, err := fc.dataConn(ctx)
	if err != nil {
		return nil, err
	}
	code, _, err := fc.cmd(ctx, verb+" "+remote)
	if err != nil {
		data.Close()
		return nil, err
	}
	if code == 550 {
		data.Close()
		return nil, ErrNotFound
	}
	if code == 530 {
		data.Close()
		return nil, ErrUnauthorized
	}
	if code != 150 && code != 125 {
		data.Close()
		if verb == "MLSD" {
			// Advertised but refused (some servers gate MLSD):
			// fall back to LIST once.
			fc.mlsd = false
			return fc.list(ctx, remote, dir)
		}
		return nil, fmt.Errorf("读目录失败（%d）", code)
	}
	body, err := readData(ctx, data, 8<<20)
	data.Close()
	if err != nil {
		return nil, err
	}
	if code, _, err := fc.readReply(ctx); err != nil {
		return nil, err
	} else if code != 226 && code != 250 {
		return nil, fmt.Errorf("读目录失败（%d）", code)
	}
	var entries []Entry
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e Entry
		var ok bool
		if verb == "MLSD" {
			e, ok = parseMLSDLine(line)
		} else {
			e, ok = parseLISTLine(line)
		}
		if !ok || e.Name == "." || e.Name == ".." {
			continue
		}
		e.Path = joinPath(dir, e.Name)
		entries = append(entries, e)
	}
	return sortEntries(entries), nil
}

// readData reads a data connection to EOF (capped), aborting when
// ctx is cancelled.
func readData(ctx context.Context, data net.Conn, limit int64) ([]byte, error) {
	stop := context.AfterFunc(ctx, func() { data.Close() })
	defer stop()
	body, err := io.ReadAll(io.LimitReader(data, limit))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("FTP 数据传输中断：%w", err)
	}
	return body, nil
}

// parseMLSDLine parses one RFC 3659 MLSD line:
// "type=file;size=123;modify=20250101000000; name.mkv"
func parseMLSDLine(line string) (Entry, bool) {
	facts, name, ok := strings.Cut(line, "; ")
	if !ok || name == "" {
		return Entry{}, false
	}
	e := Entry{Name: name}
	for _, fact := range strings.Split(facts, ";") {
		key, value, ok := strings.Cut(fact, "=")
		if !ok {
			continue
		}
		switch strings.ToLower(key) {
		case "type":
			switch strings.ToLower(value) {
			case "dir":
				e.IsDir = true
			case "file":
			default: // cdir/pdir and anything else: not an entry
				return Entry{}, false
			}
		case "size":
			e.Size, _ = strconv.ParseInt(value, 10, 64)
		case "modify":
			e.ModTime = parseFTPTime(value)
		}
	}
	return e, true
}

func parseFTPTime(value string) time.Time {
	value = strings.TrimSpace(value)
	if i := strings.Index(value, "."); i >= 0 {
		value = value[:i]
	}
	t, err := time.ParseInLocation("20060102150405", value, time.UTC)
	if err != nil {
		return time.Time{}
	}
	return t
}

var listMonths = map[string]time.Month{
	"jan": time.January, "feb": time.February, "mar": time.March,
	"apr": time.April, "may": time.May, "jun": time.June,
	"jul": time.July, "aug": time.August, "sep": time.September,
	"oct": time.October, "nov": time.November, "dec": time.December,
}

// parseLISTLine parses Unix ("-rw-r--r-- 1 u g 123 Jan  1  2025
// name", symlinks "name -> target") and DOS ("01-01-25  01:00PM
// <DIR> name") LIST lines. Names with spaces survive because the
// name is everything after the fixed fields.
func parseLISTLine(line string) (Entry, bool) {
	fields := strings.Fields(line)
	if len(fields) < 4 {
		return Entry{}, false
	}
	// DOS format.
	if len(fields[0]) == 8 && fields[0][2] == '-' && fields[0][5] == '-' {
		e := Entry{}
		rest := fields[2:]
		if strings.EqualFold(fields[2], "<DIR>") {
			e.IsDir = true
		} else {
			e.Size, _ = strconv.ParseInt(fields[2], 10, 64)
		}
		if len(rest) < 2 {
			return Entry{}, false
		}
		e.Name = strings.Join(rest[1:], " ")
		if t, err := time.ParseInLocation("01-02-06 03:04PM", fields[0]+" "+strings.ToUpper(fields[1]), time.Local); err == nil {
			e.ModTime = t
		}
		return e, e.Name != ""
	}
	// Unix format: perms links owner group size month day time/year name
	if len(fields) < 9 || len(fields[0]) < 10 {
		return Entry{}, false
	}
	month, ok := listMonths[strings.ToLower(fields[5])]
	if !ok {
		return Entry{}, false
	}
	day, err := strconv.Atoi(fields[6])
	if err != nil {
		return Entry{}, false
	}
	e := Entry{IsDir: fields[0][0] == 'd'}
	e.Size, _ = strconv.ParseInt(fields[4], 10, 64)
	name := strings.Join(fields[8:], " ")
	if target, _, isLink := strings.Cut(name, " -> "); isLink {
		name = target
		// A symlink's target type is unknowable from LIST; treat
		// extensionless links as directories so they stay browsable,
		// video-named links as files.
		e.IsDir = !IsVideoName(name) && !IsImageName(name)
	}
	e.Name = name
	now := time.Now()
	if year, err := strconv.Atoi(fields[7]); err == nil {
		e.ModTime = time.Date(year, month, day, 0, 0, 0, 0, time.Local)
	} else if hm := strings.Split(fields[7], ":"); len(hm) == 2 {
		hour, _ := strconv.Atoi(hm[0])
		minute, _ := strconv.Atoi(hm[1])
		e.ModTime = time.Date(now.Year(), month, day, hour, minute, 0, 0, time.Local)
		if e.ModTime.After(now.Add(48 * time.Hour)) {
			e.ModTime = e.ModTime.AddDate(-1, 0, 0)
		}
	}
	return e, e.Name != ""
}

// size asks the server for a file's size (-1 when unknown).
func (fc *ftpConn) size(ctx context.Context, remote string) int64 {
	code, text, err := fc.cmd(ctx, "SIZE "+remote)
	if err != nil || code != 213 {
		return -1
	}
	fields := strings.Fields(text)
	if len(fields) < 2 {
		return -1
	}
	n, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// retr starts a download of remote from offset (REST when offset>0)
// and returns the data connection. The caller reads it to EOF (or
// the wanted length), closes it, then reads the final reply.
func (fc *ftpConn) retr(ctx context.Context, remote string, offset int64) (net.Conn, error) {
	data, err := fc.dataConn(ctx)
	if err != nil {
		return nil, err
	}
	if offset > 0 {
		if !fc.rest {
			data.Close()
			return nil, errors.New("这个 FTP 服务器不支持断点续传（REST），无法拖动进度")
		}
		code, _, err := fc.cmd(ctx, "REST "+strconv.FormatInt(offset, 10))
		if err != nil {
			data.Close()
			return nil, err
		}
		if code != 350 {
			data.Close()
			return nil, fmt.Errorf("这个 FTP 服务器拒绝断点续传（%d），无法拖动进度", code)
		}
	}
	code, _, err := fc.cmd(ctx, "RETR "+remote)
	if err != nil {
		data.Close()
		return nil, err
	}
	switch code {
	case 150, 125:
		return data, nil
	case 550:
		data.Close()
		return nil, ErrNotFound
	case 530:
		data.Close()
		return nil, ErrUnauthorized
	default:
		data.Close()
		return nil, fmt.Errorf("打开文件失败（%d）", code)
	}
}

// finishTransfer reads the final reply after a data connection
// closes. Best-effort: the bytes already arrived.
func (fc *ftpConn) finishTransfer(ctx context.Context) {
	_, _, _ = fc.readReply(ctx)
}

func (c *ftpClient) Fetch(ctx context.Context, filePath string, limit int64) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fc, err := c.shared(ctx)
	if err != nil {
		return nil, err
	}
	data, err := fc.retr(ctx, c.remotePath(filePath), 0)
	if err != nil {
		if !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrUnauthorized) {
			c.reset()
		}
		return nil, err
	}
	body, err := readData(ctx, data, limit)
	data.Close()
	fc.finishTransfer(ctx)
	if err != nil {
		c.reset()
		return nil, err
	}
	return body, nil
}

// parseByteRange parses a single "bytes=start-end" / "bytes=start-"
// / "bytes=-suffix" Range header against size (-1 unknown). ok is
// false for absent, multi-range or malformed headers, which the
// caller answers with a full 200 like http.ServeContent does for
// ranges it cannot honour. satisfiable is false when start is at or
// past the end of a known-size file.
func parseByteRange(header string, size int64) (start, end int64, ok, satisfiable bool) {
	header = strings.TrimSpace(header)
	if !strings.HasPrefix(header, "bytes=") {
		return 0, -1, false, true
	}
	spec := strings.TrimSpace(strings.TrimPrefix(header, "bytes="))
	if spec == "" || strings.Contains(spec, ",") {
		return 0, -1, false, true
	}
	lo, hi, found := strings.Cut(spec, "-")
	if !found {
		return 0, -1, false, true
	}
	lo, hi = strings.TrimSpace(lo), strings.TrimSpace(hi)
	if lo == "" {
		// Suffix range: last N bytes; needs a known size.
		n, err := strconv.ParseInt(hi, 10, 64)
		if err != nil || n <= 0 || size < 0 {
			return 0, -1, false, true
		}
		start = max(size-n, 0)
		return start, size - 1, true, size > 0
	}
	start, err := strconv.ParseInt(lo, 10, 64)
	if err != nil || start < 0 {
		return 0, -1, false, true
	}
	end = -1
	if hi != "" {
		end, err = strconv.ParseInt(hi, 10, 64)
		if err != nil || end < start {
			return 0, -1, false, true
		}
	}
	if size >= 0 {
		if start >= size {
			return start, end, true, false
		}
		if end < 0 || end >= size {
			end = size - 1
		}
	}
	return start, end, true, true
}

var ftpContentTypes = map[string]string{
	".mkv": "video/x-matroska", ".mp4": "video/mp4", ".m4v": "video/mp4",
	".mov": "video/quicktime", ".webm": "video/webm", ".avi": "video/x-msvideo",
	".ts": "video/mp2t", ".m2ts": "video/mp2t", ".flv": "video/x-flv",
	".wmv": "video/x-ms-wmv", ".mpg": "video/mpeg", ".mpeg": "video/mpeg",
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png",
	".webp": "image/webp", ".gif": "image/gif",
}

func ftpContentType(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if ct, ok := ftpContentTypes[ext]; ok {
		return ct
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

// ServeFile streams one file to the loopback proxy on its own FTP
// connection, honouring Range via REST so seeks do not re-download
// from byte zero.
func (c *ftpClient) ServeFile(w http.ResponseWriter, r *http.Request, filePath string) {
	ctx := r.Context()
	fc, err := c.dial(ctx)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, ErrUnauthorized) {
			status = http.StatusUnauthorized
		}
		http.Error(w, err.Error(), status)
		return
	}
	defer fc.close()
	remote := c.remotePath(filePath)
	size := fc.size(ctx, remote)
	start, end, ranged, satisfiable := parseByteRange(r.Header.Get("Range"), size)
	if ranged && !satisfiable {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		http.Error(w, "请求的位置超出了文件大小", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if !ranged {
		start, end = 0, -1
		if size > 0 {
			end = size - 1
		}
	}
	length := int64(-1)
	if end >= start && end >= 0 {
		length = end - start + 1
	}
	h := w.Header()
	h.Set("Content-Type", ftpContentType(filePath))
	h.Set("Accept-Ranges", "bytes")
	if length >= 0 {
		h.Set("Content-Length", strconv.FormatInt(length, 10))
	}
	if ranged {
		if size >= 0 {
			h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		} else if end >= 0 {
			h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/*", start, end))
		}
	}
	if r.Method == http.MethodHead {
		if size < 0 {
			// Existence check for HEAD when SIZE is unsupported.
			data, err := fc.retr(ctx, remote, 0)
			if err != nil {
				ftpHTTPError(w, err)
				return
			}
			data.Close()
			fc.finishTransfer(ctx)
		}
		if ranged {
			w.WriteHeader(http.StatusPartialContent)
		}
		return
	}
	data, err := fc.retr(ctx, remote, start)
	if err != nil {
		// Headers above are not yet written; replace them.
		for key := range h {
			delete(h, key)
		}
		ftpHTTPError(w, err)
		return
	}
	if ranged {
		w.WriteHeader(http.StatusPartialContent)
	}
	var src io.Reader = data
	if length >= 0 {
		src = io.LimitReader(data, length)
	}
	stop := context.AfterFunc(ctx, func() { data.Close() })
	_, copyErr := io.CopyBuffer(w, src, make([]byte, 64<<10))
	stop()
	data.Close()
	if copyErr == nil && ctx.Err() == nil {
		fc.finishTransfer(ctx)
	}
	// On client disconnect or a short read the connection is closed
	// by the deferred close; nothing more can be told to the player.
}

func ftpHTTPError(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	switch {
	case errors.Is(err, ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, ErrUnauthorized):
		status = http.StatusUnauthorized
	}
	http.Error(w, err.Error(), status)
}
