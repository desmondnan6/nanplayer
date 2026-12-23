package fileserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hirochachacha/go-smb2"
)

// SMBConfig is one user-added SMB share. Username may carry a domain
// as "DOMAIN\\user" or "user@domain". Password stays in memory only.
type SMBConfig struct {
	Host     string // host name or IP, no scheme
	Port     int    // 0 = 445
	Share    string
	Username string
	Password string
}

type smbClient struct {
	cfg  SMBConfig
	mu   sync.Mutex
	conn net.Conn
	sess *smb2.Session
	fs   *smb2.Share
}

// NewSMB validates the address and returns a client. It does not
// connect; call List to test the server and credentials.
func NewSMB(cfg SMBConfig) (Client, error) {
	cfg.Host = strings.TrimSpace(cfg.Host)
	cfg.Share = strings.Trim(strings.TrimSpace(cfg.Share), "/\\")
	cfg.Username = strings.TrimSpace(cfg.Username)
	// Tolerate a pasted smb://host/share address in the host field.
	if strings.Contains(cfg.Host, "://") {
		rest := strings.SplitN(cfg.Host, "://", 2)[1]
		host, share, _ := strings.Cut(rest, "/")
		cfg.Host = host
		if cfg.Share == "" {
			cfg.Share = strings.Trim(share, "/")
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
	if cfg.Share == "" {
		return nil, errors.New("请填写共享名")
	}
	if cfg.Port == 0 {
		cfg.Port = 445
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return nil, errors.New("端口不对，请填 1–65535 之间的数字")
	}
	return &smbClient{cfg: cfg}, nil
}

// share returns the mounted share, dialing on first use. A failed
// dial is not cached, so fixing the network and retrying works.
func (c *smbClient) share(ctx context.Context) (*smb2.Share, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fs != nil {
		return c.fs, nil
	}
	dialer := net.Dialer{Timeout: 15 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(c.cfg.Host, strconv.Itoa(c.cfg.Port)))
	if err != nil {
		return nil, fmt.Errorf("连不上服务器：%w", err)
	}
	user, domain := splitSMBUser(c.cfg.Username)
	d := &smb2.Dialer{Initiator: &smb2.NTLMInitiator{
		User: user, Password: c.cfg.Password, Domain: domain,
	}}
	sess, err := d.DialContext(ctx, conn)
	if err != nil {
		conn.Close()
		if isSMBAuthError(err) {
			return nil, ErrUnauthorized
		}
		return nil, fmt.Errorf("SMB 登录失败：%w", err)
	}
	fs, err := sess.Mount(c.cfg.Share)
	if err != nil {
		sess.Logoff()
		conn.Close()
		if isSMBAuthError(err) {
			return nil, ErrUnauthorized
		}
		return nil, fmt.Errorf("打不开共享「%s」：%w", c.cfg.Share, err)
	}
	c.conn, c.sess, c.fs = conn, sess, fs
	return fs, nil
}

func splitSMBUser(username string) (user, domain string) {
	if d, u, ok := strings.Cut(username, "\\"); ok {
		return u, d
	}
	if u, d, ok := strings.Cut(username, "@"); ok {
		return u, d
	}
	return username, ""
}

func isSMBAuthError(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "logon failure") ||
		strings.Contains(s, "access denied") ||
		strings.Contains(s, "status_logon_failure") ||
		strings.Contains(s, "status_access_denied")
}

// reset drops a broken connection so the next call redials.
func (c *smbClient) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fs != nil {
		c.fs.Umount()
	}
	if c.sess != nil {
		c.sess.Logoff()
	}
	if c.conn != nil {
		c.conn.Close()
	}
	c.conn, c.sess, c.fs = nil, nil, nil
}

func (c *smbClient) Close() error {
	c.reset()
	return nil
}

func (c *smbClient) List(ctx context.Context, dir string) ([]Entry, error) {
	dir = cleanDir(dir)
	fs, err := c.share(ctx)
	if err != nil {
		return nil, err
	}
	name := dir
	if name == "" {
		name = "."
	}
	infos, err := fs.WithContext(ctx).ReadDir(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		if isSMBAuthError(err) {
			return nil, ErrUnauthorized
		}
		c.reset()
		return nil, fmt.Errorf("读目录失败：%w", err)
	}
	var entries []Entry
	for _, info := range infos {
		n := info.Name()
		if n == "." || n == ".." {
			continue
		}
		entries = append(entries, Entry{
			Name: n, Path: joinPath(dir, n), IsDir: info.IsDir(),
			Size: info.Size(), ModTime: info.ModTime(),
		})
	}
	return sortEntries(entries), nil
}

func (c *smbClient) open(ctx context.Context, filePath string) (*smb2.File, os.FileInfo, error) {
	fs, err := c.share(ctx)
	if err != nil {
		return nil, nil, err
	}
	f, err := fs.WithContext(ctx).Open(cleanDir(filePath))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, ErrNotFound
		}
		c.reset()
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

func (c *smbClient) ServeFile(w http.ResponseWriter, r *http.Request, filePath string) {
	f, info, err := c.open(r.Context(), filePath)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, ErrNotFound) {
			status = http.StatusNotFound
		}
		http.Error(w, err.Error(), status)
		return
	}
	defer f.Close()
	// ServeContent handles Range/If-Range against the file's
	// ReadSeeker, so seeks read only the needed SMB blocks.
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

func (c *smbClient) Fetch(ctx context.Context, filePath string, limit int64) ([]byte, error) {
	f, _, err := c.open(ctx, filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit))
}
