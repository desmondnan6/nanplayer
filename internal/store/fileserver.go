package store

// FileServer is the non-secret part of a user-added WebDAV/SMB/FTP
// server. Passwords never enter this table; they live in Secrets
// under "file.<kind>.<id>.password".
type FileServer struct {
	ID        int64
	Kind      string // "webdav" / "smb" / "ftp"
	Name      string
	Address   string // WebDAV base URL, or SMB/FTP host
	Port      int    // SMB/FTP port (0 = default); WebDAV keeps it in Address
	Share     string // SMB share name, or FTP starting directory
	Username  string
	Enabled   bool
	SortOrder int
	CreatedAt int64
	UpdatedAt int64
}

// AddFileServer inserts a file server and returns its id.
func (s *Store) AddFileServer(f FileServer) (int64, error) {
	now := s.nowUnix()
	res, err := s.db.Exec(`INSERT INTO file_servers
		(kind, name, address, port, share, username, enabled, sort_order, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		f.Kind, f.Name, f.Address, f.Port, f.Share, f.Username,
		boolInt(f.Enabled), f.SortOrder, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UpdateFileServer replaces the connection metadata of a saved server.
func (s *Store) UpdateFileServer(f FileServer) error {
	return execOne(s.db, `UPDATE file_servers SET kind = ?, name = ?, address = ?,
		port = ?, share = ?, username = ?, updated_at = ? WHERE id = ?`,
		f.Kind, f.Name, f.Address, f.Port, f.Share, f.Username, s.nowUnix(), f.ID)
}

// ListFileServers returns file servers in display order.
func (s *Store) ListFileServers() ([]FileServer, error) {
	return queryAll(s.db, func(r sqlScanner) (FileServer, error) {
		var f FileServer
		var enabled int
		err := r.Scan(&f.ID, &f.Kind, &f.Name, &f.Address, &f.Port, &f.Share,
			&f.Username, &enabled, &f.SortOrder, &f.CreatedAt, &f.UpdatedAt)
		f.Enabled = enabled != 0
		return f, err
	}, `SELECT id, kind, name, address, port, share, username, enabled,
		sort_order, created_at, updated_at FROM file_servers ORDER BY sort_order, id`)
}

// DeleteFileServer removes a file server row.
func (s *Store) DeleteFileServer(id int64) error {
	return execOne(s.db, "DELETE FROM file_servers WHERE id = ?", id)
}
