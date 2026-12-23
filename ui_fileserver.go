// File servers （文件服务器）: user-added WebDAV / SMB / FTP servers listed
// in the 媒体库 tab next to Emby/Jellyfin, managed from a sheet like
// the media-server one, and browsed as folders. Video files play
// through the loopback proxy with Range forwarding; same-folder
// poster images show as thumbnails. Passwords live in Secrets.
package main

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/fileserver"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

type fileState struct {
	servers []store.FileServer
	loaded  bool
	busy    bool
	err     string
	cancel  context.CancelFunc

	sheet  bool
	form   *store.FileServer
	kind   string
	name   string
	addr   string
	port   string
	share  string
	user   string
	pass   string
	https  bool
	remove int64

	browsing bool
	server   store.FileServer
	client   fileserver.Client
	stack    []filePage
}

type filePage struct {
	dir     string
	title   string
	entries []fileserver.Entry
	loaded  bool
	scroll  *ui.ScrollState
}

func (s *shell) ensureFiles() *fileState {
	if s.files == nil {
		s.files = &fileState{}
		s.loadFileServers()
	}
	return s.files
}

func (s *shell) loadFileServers() {
	f := s.files
	go logging.Guard("loadFileServers", func() {
		rows, err := s.svc.FileServers()
		s.update(func() {
			f.loaded = true
			if err != nil {
				f.err = err.Error()
				return
			}
			f.servers = rows
		})
	})
}

func (f *fileState) begin() context.Context {
	f.stop()
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	f.busy, f.err = true, ""
	return ctx
}

func (f *fileState) stop() {
	if f.cancel != nil {
		f.cancel()
		f.cancel = nil
	}
	f.busy = false
}

// runFile runs fn off-thread and applies its result on the UI thread.
func (s *shell) runFile(fn func(context.Context) (func(), error)) {
	f := s.ensureFiles()
	ctx := f.begin()
	go logging.Guard("runFile", func() {
		apply, err := fn(ctx)
		s.update(func() {
			if ctx.Err() != nil {
				return
			}
			f.stop()
			if err != nil {
				f.err = err.Error()
			}
			if apply != nil {
				apply()
			}
		})
	})
}

func (s *shell) openFileSettings() {
	s.closeOtherSheets("files")
	f := s.ensureFiles()
	f.sheet, f.form, f.pass, f.err, f.remove = true, nil, "", "", 0
	s.loadFileServers()
}

func (s *shell) fileBack() {
	f := s.files
	if f == nil || f.busy {
		return
	}
	switch {
	case f.form != nil:
		f.form, f.pass, f.err = nil, "", ""
	case f.sheet:
		f.sheet = false
	case f.browsing && len(f.stack) > 1:
		f.stop()
		f.stack = f.stack[:len(f.stack)-1]
	case f.browsing:
		s.closeFileBrowse()
	}
}

func (s *shell) closeFileBrowse() {
	f := s.files
	f.stop()
	f.browsing, f.stack = false, nil
	if f.client != nil {
		client := f.client
		f.client = nil
		go logging.Guard("closeFileClient", func() { client.Close() })
	}
}

// --- server rows (媒体库 tab + manage sheet share the style) ---

func fileServerSubtitle(row store.FileServer) string {
	sub := fileserver.Kind(row.Kind).DisplayName()
	if row.Username != "" {
		sub += " · " + row.Username
	}
	return sub
}

func (s *shell) fileServerRow(row store.FileServer, manage bool) {
	f := s.files
	card := ui.Column().Key(fmt.Sprintf("file-%d", row.ID)).Style(style.Width(style.Fill), style.Padding(12, 14), style.Gap(6), style.Radius(14), style.Background(colFlat)).
		Role(ui.RoleButton).Label("浏览 " + row.Name)
	card.Children(func() {
		ui.Text(row.Name).Style(style.FontSize(16), style.FontWeight(style.Bold), style.SingleLine(true), style.MaxLines(1))
		ui.Text(fileServerSubtitle(row)).Style(style.FontSize(13), style.TextColor(colMuted), style.SingleLine(true), style.MaxLines(1))
		ui.Row().Style(style.Gap(16), style.Wrap(true)).Children(func() {
			ui.Text("编辑").Style(style.FontSize(12), style.TextColor(colMuted), style.Padding(6, 4)).
				Role(ui.RoleButton).Disabled(f.busy).OnClick(s.action(func() {
				s.openFileForm(row)
			}))
			remove := "移除"
			if f.remove == row.ID {
				remove = "确认移除"
			}
			ui.Text(remove).Style(style.FontSize(12), style.TextColor(colMuted), style.Padding(6, 4)).
				Role(ui.RoleButton).Disabled(f.busy).OnClick(s.action(func() {
				if f.remove == row.ID {
					s.removeFileServer(row.ID)
				} else {
					f.remove = row.ID
				}
			}))
		})
	})
	card.OnClick(s.action(func() {
		if !f.busy {
			s.openFileBrowse(row)
		}
	}))
	_ = manage
}

// fileServersSection is the 文件服务器 block in the 媒体库 tab.
func (s *shell) fileServersSection() {
	f := s.ensureFiles()
	ui.Text("文件服务器").Style(style.FontSize(16), style.FontWeight(style.Bold), style.Padding(8, 0, 0, 0))
	ui.Text("WebDAV / SMB / FTP，点选进入目录浏览播放。").Style(style.FontSize(13), style.TextColor(colMuted))
	for _, row := range f.servers {
		s.fileServerRow(row, false)
	}
	if f.err != "" && !f.sheet {
		ui.Text(f.err).Style(style.TextColor(colAccentLt))
	}
	accentButton("＋ 添加文件服务器").Disabled(f.busy).OnClick(s.action(func() {
		s.openFileSettings()
	}))
}

func (s *shell) fileSheet() {
	f := s.files
	if f.form != nil {
		s.fileFormSheet()
		return
	}
	s.sheetShell("管理文件服务器", s.fileBack, func() {
		noticeBanner(s.credentialNotice, 0, 0)
		if f.busy {
			ui.Text("正在处理…").Style(style.TextColor(colMuted))
		}
		if f.err != "" {
			ui.Text(f.err).Style(style.TextColor(colAccentLt))
		}
		if len(f.servers) == 0 && f.loaded && !f.busy {
			ui.Text("还没添加文件服务器").Style(style.FontSize(14), style.TextColor(colMuted))
		}
		for _, row := range f.servers {
			s.fileServerRow(row, true)
		}
		accentButton("＋ 添加文件服务器").Disabled(f.busy).OnClick(s.action(func() {
			s.openFileForm(store.FileServer{})
		}))
	})
}

func (s *shell) openFileForm(row store.FileServer) {
	f := s.ensureFiles()
	f.sheet = true
	f.form = &row
	f.pass, f.err, f.remove = "", "", 0
	f.kind = row.Kind
	if f.kind == "" {
		f.kind = string(fileserver.KindWebDAV)
	}
	f.name, f.user = row.Name, row.Username
	f.addr, f.port, f.share = "", "", row.Share
	f.https = true
	if row.ID == 0 {
		return
	}
	if fileserver.Kind(row.Kind) == fileserver.KindSMB || fileserver.Kind(row.Kind) == fileserver.KindFTP {
		f.addr = row.Address
		def := 445
		if fileserver.Kind(row.Kind) == fileserver.KindFTP {
			def = 21
		}
		if row.Port != 0 && row.Port != def {
			f.port = strconv.Itoa(row.Port)
		}
		return
	}
	if u, err := url.Parse(row.Address); err == nil && u.Host != "" {
		f.https = u.Scheme != "http"
		f.addr = u.Hostname() + u.Path
		f.port = u.Port()
	} else {
		f.addr = row.Address
	}
}

func (s *shell) fileFormSheet() {
	f := s.files
	form := f.form
	title := "添加文件服务器"
	if form.ID != 0 {
		title = "编辑 " + fileserver.Kind(form.Kind).DisplayName() + " 服务器"
	}
	s.sheetShell(title, s.fileBack, func() {
		if f.form != form {
			return
		}
		noticeBanner(s.credentialNotice, 0, 0)
		if form.ID == 0 {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				chip("WebDAV", f.kind == string(fileserver.KindWebDAV)).Role(ui.RoleButton).Label("WebDAV").Checked(f.kind == string(fileserver.KindWebDAV)).Disabled(f.busy).OnClick(s.action(func() {
					f.kind = string(fileserver.KindWebDAV)
				}))
				chip("SMB", f.kind == string(fileserver.KindSMB)).Role(ui.RoleButton).Label("SMB").Checked(f.kind == string(fileserver.KindSMB)).Disabled(f.busy).OnClick(s.action(func() {
					f.kind = string(fileserver.KindSMB)
				}))
				chip("FTP", f.kind == string(fileserver.KindFTP)).Role(ui.RoleButton).Label("FTP").Checked(f.kind == string(fileserver.KindFTP)).Disabled(f.busy).OnClick(s.action(func() {
					f.kind = string(fileserver.KindFTP)
				}))
			})
		}
		fieldLabel("名称（可选）")
		fieldInput(&f.name, "给这个服务器起个名").Label("名称").Disabled(f.busy)
		if fileserver.Kind(f.kind) == fileserver.KindSMB {
			fieldLabel("主机地址")
			fieldInput(&f.addr, "example.com").Keyboard(ui.KeyboardURL).Label("主机地址").Disabled(f.busy)
			fieldLabel("共享名")
			fieldInput(&f.share, "共享文件夹名").Label("共享名").Disabled(f.busy)
			fieldLabel("端口（可选，默认 445）")
			fieldInput(&f.port, "445").Keyboard(ui.KeyboardNumber).Label("端口").Disabled(f.busy)
		} else if fileserver.Kind(f.kind) == fileserver.KindFTP {
			fieldLabel("主机地址")
			fieldInput(&f.addr, "example.com").Keyboard(ui.KeyboardURL).Label("主机地址").Disabled(f.busy)
			fieldLabel("起始目录（可选）")
			fieldInput(&f.share, "留空为登录目录").Label("起始目录").Disabled(f.busy)
			fieldLabel("端口（可选，默认 21）")
			fieldInput(&f.port, "21").Keyboard(ui.KeyboardNumber).Label("端口").Disabled(f.busy)
			ui.Text("FTP 是明文协议，账号密码不加密传输（不支持 FTPS）；用户名留空为匿名登录。").Style(style.FontSize(12), style.TextColor(colMuted))
		} else {
			fieldLabel("服务器地址")
			fieldInput(&f.addr, "example.com/dav").Keyboard(ui.KeyboardURL).Label("服务器地址").Disabled(f.busy)
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				chip("https", f.https).Role(ui.RoleButton).Label("使用 https").Checked(f.https).Disabled(f.busy).OnClick(s.action(func() {
					f.https = true
				}))
				chip("http", !f.https).Role(ui.RoleButton).Label("使用 http").Checked(!f.https).Disabled(f.busy).OnClick(s.action(func() {
					f.https = false
				}))
			})
			fieldLabel("端口（可选，https 常用 443）")
			fieldInput(&f.port, "443").Keyboard(ui.KeyboardNumber).Label("端口").Disabled(f.busy)
		}
		fieldLabel("用户名")
		fieldInput(&f.user, "服务器用户名").Label("用户名").Disabled(f.busy)
		passLabel := "密码"
		if form.ID != 0 {
			passLabel = "密码（留空不改）"
		}
		fieldLabel(passLabel)
		password := fieldInput(&f.pass, "服务器密码").Password(true).Keyboard(ui.KeyboardASCII).ReturnKey(ui.ReturnGo)
		password.Label("密码").Disabled(f.busy)
		label := "保存并测试连接"
		if f.busy {
			label = "正在连接…"
		}
		save := s.action(func() {
			if !f.busy {
				s.saveFileServer()
			}
		})
		accentButton(label).Disabled(f.busy).OnClick(save)
		password.OnSubmit(save)
		if f.err != "" {
			ui.Text(f.err).Style(style.FontSize(13), style.TextColor(colAccentLt))
		}
	})
}

func (s *shell) saveFileServer() {
	f := s.files
	row := *f.form
	row.Kind = f.kind
	row.Name = strings.TrimSpace(f.name)
	row.Username = strings.TrimSpace(f.user)
	password := f.pass
	if fileserver.Kind(f.kind) == fileserver.KindSMB || fileserver.Kind(f.kind) == fileserver.KindFTP {
		row.Address = strings.TrimSpace(f.addr)
		row.Share = strings.TrimSpace(f.share)
		row.Port = 0
		if p := strings.TrimSpace(f.port); p != "" {
			n, err := strconv.Atoi(p)
			if err != nil || n < 1 || n > 65535 {
				f.err = "端口不对，请填 1–65535 之间的数字"
				return
			}
			row.Port = n
		}
		if row.Address == "" {
			f.err = "请填写主机地址"
			return
		}
		if fileserver.Kind(f.kind) == fileserver.KindSMB && row.Share == "" {
			f.err = "请填写共享名"
			return
		}
	} else {
		address := strings.TrimSpace(f.addr)
		if address == "" {
			f.err = "请填写服务器地址"
			return
		}
		composed, err := composeMediaAddress(address, f.port, f.https)
		if err != nil {
			f.err = err.Error()
			return
		}
		row.Address, row.Share, row.Port = composed, "", 0
	}
	f.pass = ""
	s.runFile(func(ctx context.Context) (func(), error) {
		if _, err := s.svc.SaveFileServer(ctx, row, password); err != nil {
			return nil, err
		}
		return func() {
			f.form = nil
			s.loadFileServers()
		}, nil
	})
}

func (s *shell) removeFileServer(id int64) {
	f := s.files
	s.runFile(func(ctx context.Context) (func(), error) {
		if err := s.svc.RemoveFileServer(id); err != nil {
			return func() { f.remove = 0 }, err
		}
		return func() {
			f.remove = 0
			if f.browsing && f.server.ID == id {
				s.closeFileBrowse()
			}
			s.loadFileServers()
		}, nil
	})
}

// --- browsing ---

func (s *shell) openFileBrowse(row store.FileServer) {
	f := s.ensureFiles()
	f.sheet, f.form = false, nil
	if f.client != nil {
		f.client.Close()
		f.client = nil
	}
	f.server = row
	f.browsing = true
	f.stack = []filePage{{dir: "", title: row.Name}}
	s.runFile(func(ctx context.Context) (func(), error) {
		_, client, err := s.svc.FileClient(row.ID)
		if err != nil {
			return nil, err
		}
		entries, err := client.List(ctx, "")
		if err != nil {
			client.Close()
			return nil, err
		}
		return func() {
			f.client = client
			f.stack[0].entries = entries
			f.stack[0].loaded = true
		}, nil
	})
}

func (s *shell) openFileDir(entry fileserver.Entry) {
	f := s.files
	f.stack = append(f.stack, filePage{dir: entry.Path, title: entry.Name})
	idx := len(f.stack) - 1
	client := f.client
	s.runFile(func(ctx context.Context) (func(), error) {
		entries, err := client.List(ctx, entry.Path)
		if err != nil {
			return nil, err
		}
		return func() {
			if idx < len(f.stack) && f.stack[idx].dir == entry.Path {
				f.stack[idx].entries = entries
				f.stack[idx].loaded = true
			}
		}, nil
	})
}

func (s *shell) reloadFilePage() {
	f := s.files
	idx := len(f.stack) - 1
	dir, client := f.stack[idx].dir, f.client
	s.runFile(func(ctx context.Context) (func(), error) {
		entries, err := client.List(ctx, dir)
		if err != nil {
			return nil, err
		}
		return func() {
			if idx < len(f.stack) && f.stack[idx].dir == dir {
				f.stack[idx].entries = entries
				f.stack[idx].loaded = true
			}
		}, nil
	})
}

func (s *shell) fileBrowseView() {
	f := s.files
	page := &f.stack[len(f.stack)-1]
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Padding(4, 16), style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			backControl("返回").OnClick(s.action(s.fileBack))
			ui.Column().Style(style.Grow(1), style.Basis(0), style.Gap(1)).Children(func() {
				ui.Text(page.title).Style(style.FontSize(17), style.FontWeight(style.Bold), style.SingleLine(true), style.MaxLines(1))
				ui.Text(fileServerSubtitle(f.server)).Style(style.FontSize(12), style.TextColor(colMuted), style.SingleLine(true), style.MaxLines(1))
			})
		})
		pageScroll().TrackScroll(keepScroll(&page.scroll)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(8, 16, tabPageBottomPadding, 16), style.Gap(8)).Children(func() {
				switch {
				case f.busy && !page.loaded:
					ui.Text("正在加载…").Style(style.TextColor(colMuted))
				case f.err != "":
					ui.Text(f.err).Style(style.TextColor(colAccentLt))
					ui.Button("重试").OnClick(s.action(func() {
						if f.client == nil {
							s.openFileBrowse(f.server)
						} else {
							s.reloadFilePage()
						}
					}))
				case page.loaded && len(page.entries) == 0:
					ui.Text("这个目录是空的").Style(style.TextColor(colMuted))
				}
				for _, entry := range page.entries {
					s.fileEntryRow(page, entry)
				}
			})
		})
	})
}

func (s *shell) fileEntryRow(page *filePage, entry fileserver.Entry) {
	f := s.files
	row := ui.Row().Key(entry.Path).Style(style.Width(style.Fill), style.Padding(8, 10), style.Gap(12), style.Align(style.Center), style.Radius(14), style.Background(colFlat))
	if entry.IsDir || entry.IsVideo() {
		row.Role(ui.RoleButton).Label(entry.Name)
	}
	row.Children(func() {
		if entry.IsVideo() && entry.PosterPath != "" && f.client != nil {
			filePoster(f.client, f.server.ID, entry.PosterPath).
				Style(style.Width(48), style.Height(64), style.Radius(8), style.NoShrink(true))
		} else {
			icon := iconLayers
			if entry.IsVideo() {
				icon = iconPlay
			}
			ui.Row().Style(style.Width(48), style.Height(64), style.Radius(8), style.Background(colFlat2), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
				iconBox(22, colMuted, icon)
			})
		}
		ui.Column().Style(style.Grow(1), style.Basis(0), style.Gap(3)).Children(func() {
			nameCol := colText
			if !entry.IsDir && !entry.IsVideo() {
				nameCol = colMuted
			}
			ui.Text(entry.Name).Style(style.FontSize(15), style.TextColor(nameCol), style.SingleLine(true), style.MaxLines(2))
			if sub := fileEntrySubtitle(entry); sub != "" {
				ui.Text(sub).Style(style.FontSize(12), style.TextColor(colMuted), style.SingleLine(true), style.MaxLines(1))
			}
		})
		if entry.IsDir {
			ui.Text("›").Style(style.FontSize(16), style.TextColor(colFaint), style.NoShrink(true))
		}
	})
	if entry.IsDir {
		row.OnClick(s.action(func() {
			if !f.busy {
				s.openFileDir(entry)
			}
		}))
	} else if entry.IsVideo() {
		row.OnClick(s.action(func() {
			s.openFilePlayer(page, entry)
		}))
	}
}

func fileEntrySubtitle(entry fileserver.Entry) string {
	if entry.IsDir {
		return "文件夹"
	}
	parts := []string{strings.ToUpper(strings.TrimPrefix(path.Ext(entry.Name), "."))}
	if entry.Size > 0 {
		parts = append(parts, formatBytes(entry.Size))
	}
	if !entry.ModTime.IsZero() {
		parts = append(parts, entry.ModTime.Format("2006-01-02"))
	}
	return strings.Join(parts, " · ")
}

func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

// filePoster loads a same-folder poster through the authenticated
// client; the cache key carries no credentials.
func filePoster(client fileserver.Client, serverID int64, posterPath string) *ui.ImageElement {
	key := fmt.Sprintf("file:%d:%s", serverID, posterPath)
	return posterImageWith(key, key, 360, func() (ui.ImageSource, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		data, err := client.Fetch(ctx, posterPath, posterBodyLimit)
		if err != nil {
			return nil, err
		}
		return decodePoster(data, 360)
	})
}

// openFilePlayer plays a video with its folder's videos as the
// episode list, so 上一集/下一集 walk the folder.
func (s *shell) openFilePlayer(page *filePage, entry fileserver.Entry) {
	f := s.files
	var episodes []catalog.Episode
	index := 0
	for _, e := range page.entries {
		if !e.IsVideo() {
			continue
		}
		if e.Path == entry.Path {
			index = len(episodes)
		}
		episodes = append(episodes, catalog.Episode{ID: e.Path, Name: e.Name})
	}
	title := strings.TrimSuffix(entry.Name, path.Ext(entry.Name))
	s.launchPlayer(&playerState{
		title: title, fileClient: f.client, fileServerName: f.server.Name,
		detail: catalog.Detail{Sources: []catalog.Source{{
			Name:     fileserver.Kind(f.server.Kind).DisplayName(),
			Episodes: episodes,
		}}},
		epIdx: index, epRevealed: -1, fromTab: tabPrivate,
	})
}
