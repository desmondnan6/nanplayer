package app

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/fileserver"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

// FileServers returns the saved WebDAV/SMB/FTP servers.
func (s *Service) FileServers() ([]store.FileServer, error) {
	if s.store == nil {
		return nil, ErrNoStore
	}
	rows, err := s.store.ListFileServers()
	var servers []store.FileServer
	for _, row := range rows {
		if row.Enabled && fileserver.Kind(row.Kind).DisplayName() != "" {
			servers = append(servers, row)
		}
	}
	return servers, err
}

func filePasswordKey(row store.FileServer) string {
	return fmt.Sprintf("file.%s.%d.password", row.Kind, row.ID)
}

func fileClient(row store.FileServer, password string) (fileserver.Client, error) {
	switch fileserver.Kind(row.Kind) {
	case fileserver.KindWebDAV:
		return fileserver.NewWebDAV(fileserver.WebDAVConfig{
			BaseURL: row.Address, Username: row.Username, Password: password,
		})
	case fileserver.KindSMB:
		return fileserver.NewSMB(fileserver.SMBConfig{
			Host: row.Address, Port: row.Port, Share: row.Share,
			Username: row.Username, Password: password,
		})
	case fileserver.KindFTP:
		return fileserver.NewFTP(fileserver.FTPConfig{
			Host: row.Address, Port: row.Port, Root: row.Share,
			Username: row.Username, Password: password,
		})
	}
	return nil, errors.New("不支持的服务器类型")
}

// SaveFileServer tests the connection (listing the root) and only
// then saves it: metadata in the store, password in Secrets. An
// existing.ID updates that row; a blank password on update keeps the
// saved one.
func (s *Service) SaveFileServer(ctx context.Context, row store.FileServer, password string) (store.FileServer, error) {
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()
	if s.store == nil {
		return store.FileServer{}, ErrNoStore
	}
	row.Kind = strings.TrimSpace(row.Kind)
	row.Name = strings.TrimSpace(row.Name)
	row.Address = strings.TrimSpace(row.Address)
	row.Share = strings.TrimSpace(row.Share)
	row.Username = strings.TrimSpace(row.Username)
	if fileserver.Kind(row.Kind).DisplayName() == "" {
		return store.FileServer{}, errors.New("请选择 WebDAV、SMB 或 FTP")
	}
	secret := s.secretStore()
	if row.ID != 0 {
		existing, err := s.fileServer(row.ID)
		if err != nil {
			return store.FileServer{}, err
		}
		row.Enabled, row.SortOrder = existing.Enabled, existing.SortOrder
		if password == "" {
			saved, found, err := secret.Get(filePasswordKey(existing))
			if err != nil {
				return store.FileServer{}, errors.New("无法读取系统凭证")
			}
			if found {
				password = saved
			}
		}
	} else {
		row.Enabled = true
	}
	if row.Name == "" {
		row.Name = defaultFileServerName(row)
	}
	// Test before saving so a typo does not leave a dead entry.
	client, err := fileClient(row, password)
	if err != nil {
		return store.FileServer{}, err
	}
	testCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	_, err = client.List(testCtx, "")
	cancel()
	client.Close()
	if err != nil {
		return store.FileServer{}, err
	}
	if err := ctx.Err(); err != nil {
		return store.FileServer{}, err
	}
	isNew := row.ID == 0
	if isNew {
		row.ID, err = s.store.AddFileServer(row)
	} else {
		err = s.store.UpdateFileServer(row)
	}
	if err != nil {
		return store.FileServer{}, err
	}
	if err := secret.Set(filePasswordKey(row), password); err != nil {
		if isNew {
			_ = s.store.DeleteFileServer(row.ID)
			return store.FileServer{}, errors.New("无法保存系统凭证")
		}
		// Keep the row; the user can re-enter the password.
		return row, errors.New("服务器已保存，但密码没能存进系统凭证，请重新编辑保存")
	}
	return row, nil
}

func defaultFileServerName(row store.FileServer) string {
	if fileserver.Kind(row.Kind) == fileserver.KindSMB {
		return row.Address + "/" + row.Share
	}
	if fileserver.Kind(row.Kind) == fileserver.KindFTP {
		return row.Address
	}
	if u, err := url.Parse(row.Address); err == nil && u.Host != "" {
		return u.Host
	}
	return row.Address
}

func (s *Service) fileServer(id int64) (store.FileServer, error) {
	rows, err := s.FileServers()
	if err != nil {
		return store.FileServer{}, err
	}
	for _, row := range rows {
		if row.ID == id {
			return row, nil
		}
	}
	return store.FileServer{}, store.ErrNotFound
}

// FileClient builds a connected-on-demand client for a saved server,
// reading its password from Secrets. Caller closes the client.
func (s *Service) FileClient(id int64) (store.FileServer, fileserver.Client, error) {
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()
	row, err := s.fileServer(id)
	if err != nil {
		return store.FileServer{}, nil, err
	}
	password, _, err := s.secretStore().Get(filePasswordKey(row))
	if err != nil {
		return store.FileServer{}, nil, errors.New("无法读取系统凭证")
	}
	client, err := fileClient(row, password)
	return row, client, err
}

// RemoveFileServer deletes the row and its saved password.
func (s *Service) RemoveFileServer(id int64) error {
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()
	row, err := s.fileServer(id)
	if err != nil {
		return err
	}
	if err := s.secretStore().Delete(filePasswordKey(row)); err != nil {
		return errors.New("无法删除系统凭证")
	}
	return s.store.DeleteFileServer(id)
}
