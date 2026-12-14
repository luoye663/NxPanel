package repo

import (
	"context"
	"database/sql"
	"time"
)

type CertificateSite struct {
	SiteID        string `json:"site_id"`
	PrimaryDomain string `json:"primary_domain"`
}

type CertificateAssociation struct {
	CertificateID string
	ConfigPath    string
	FileHash      string
	ServerHash    string
	CertPath      string
	KeyPath       string
	CertSHA256    string
}

func (r *CertificateRepo) GetSiteAssociation(ctx context.Context, siteID string) (*CertificateAssociation, error) {
	var a CertificateAssociation
	err := r.db.QueryRowContext(ctx, `SELECT cs.certificate_id,cs.config_path,cs.file_hash,cs.server_hash,cs.cert_path,cs.key_path,COALESCE(c.cert_sha256,'')
		FROM certificate_sites cs JOIN certificates c ON c.id=cs.certificate_id WHERE cs.site_id=?`, siteID).
		Scan(&a.CertificateID, &a.ConfigPath, &a.FileHash, &a.ServerHash, &a.CertPath, &a.KeyPath, &a.CertSHA256)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (r *CertificateRepo) AssociatedSites(id string) ([]CertificateSite, error) {
	rows, err := r.db.Query(`SELECT DISTINCT s.id, s.primary_domain FROM sites s
		LEFT JOIN certificate_sites cs ON cs.site_id=s.id
		LEFT JOIN site_ssl ssl ON ssl.site_id=s.id
		JOIN certificates c ON c.id=?
		WHERE cs.certificate_id=c.id OR ssl.cert_store_id=c.id
		OR ssl.cert_path=c.cert_path OR ssl.key_path=c.key_path
		OR (c.cert_sha256<>'' AND ssl.cert_sha256=c.cert_sha256)
		ORDER BY s.primary_domain`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]CertificateSite, 0)
	for rows.Next() {
		var site CertificateSite
		if err := rows.Scan(&site.SiteID, &site.PrimaryDomain); err != nil {
			return nil, err
		}
		result = append(result, site)
	}
	return result, rows.Err()
}

// AdoptExternal atomically reuses the existing store and records the exact
// external references. Neither this method nor its caller writes any files.
func (r *CertificateRepo) AdoptExternal(ctx context.Context, c *Certificate, siteID, configPath, fileHash, serverHash string, operationID ...string) (string, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339)
	_, err = tx.ExecContext(ctx, `INSERT INTO certificates
		(id,name,domains_json,issuer,subject,not_before,not_after,cert_sha256,key_sha256,cert_path,key_path,created_at,updated_at,source)
		SELECT ?,?,?,?,?,?,?,?,?,?,?,?,?,'external' WHERE NOT EXISTS (SELECT 1 FROM certificates WHERE cert_sha256=?)`,
		c.ID, c.Name, c.DomainsJSON, c.Issuer, c.Subject, c.NotBefore, c.NotAfter, c.CertSHA256, c.KeySHA256, c.CertPath, c.KeyPath, now, now, c.CertSHA256)
	if err != nil {
		return "", err
	}
	var id string
	if err = tx.QueryRowContext(ctx, `SELECT id FROM certificates WHERE cert_sha256=? ORDER BY created_at,id LIMIT 1`, c.CertSHA256).Scan(&id); err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO certificate_sites
		(site_id,certificate_id,config_path,file_hash,server_hash,cert_path,key_path) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT(site_id) DO UPDATE SET certificate_id=excluded.certificate_id,config_path=excluded.config_path,
		file_hash=excluded.file_hash,server_hash=excluded.server_hash,cert_path=excluded.cert_path,key_path=excluded.key_path`,
		siteID, id, configPath, fileHash, serverHash, c.CertPath, c.KeyPath)
	if err != nil {
		return "", err
	}
	// Refresh existing metadata without creating SSL desired state or changing
	// enabled/listen/HTTPS policy. This is also the post-apply recovery path.
	if _, err = tx.ExecContext(ctx, `UPDATE site_ssl SET cert_path=?,key_path=?,cert_sha256=?,key_sha256=?,issuer=?,subject=?,not_before=?,not_after=?,dns_names_json=?,cert_store_id=?,updated_at=? WHERE site_id=?`, c.CertPath, c.KeyPath, c.CertSHA256, c.KeySHA256, c.Issuer, c.Subject, c.NotBefore, c.NotAfter, c.DomainsJSON, id, now, siteID); err != nil {
		return "", err
	}
	current := ""
	if len(operationID) > 0 {
		current = operationID[0]
	}
	if _, err = tx.ExecContext(ctx, `UPDATE operations SET status='failed',error_message='实际证书引用已由后续扫描/局部替换对账取代',finished_at=? WHERE target_type='site' AND target_id=? AND action='site.ssl.replace' AND status='pending' AND id<>?`, now, siteID, current); err != nil {
		return "", err
	}
	return id, tx.Commit()
}

// ForgetExternal never removes an external certificate or private key file.
func (r *CertificateRepo) ForgetExternal(ctx context.Context, id string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM certificate_sites WHERE certificate_id=?`, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE site_ssl SET cert_store_id=NULL WHERE cert_store_id=?`, id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM certificates WHERE id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// SitesForList 按单证书查询的五种关联条件批量匹配。独立等值连接便于 SQLite 使用索引，
// UNION 按证书和站点去重，同一站点同时命中路径、指纹和证书 ID 时只显示一次。
func (r *CertificateRepo) SitesForList(certs []*Certificate) (map[string][]CertificateSite, error) {
	// 单条查询无需构建批量连接的临时索引。
	if len(certs) == 1 {
		id := certs[0].ID
		sites, err := r.AssociatedSites(id)
		return map[string][]CertificateSite{id: sites}, err
	}
	rows, err := r.db.Query(`WITH links(cert_id,site_id) AS (
 SELECT certificate_id,site_id FROM certificate_sites
 UNION SELECT cert_store_id,site_id FROM site_ssl WHERE cert_store_id IS NOT NULL
 UNION SELECT c.id,s.site_id FROM certificates c JOIN site_ssl s ON s.cert_path=c.cert_path
 UNION SELECT c.id,s.site_id FROM certificates c JOIN site_ssl s ON s.key_path=c.key_path
 UNION SELECT c.id,s.site_id FROM certificates c JOIN site_ssl s ON s.cert_sha256=c.cert_sha256 WHERE c.cert_sha256<>''
 ) SELECT l.cert_id,s.id,s.primary_domain FROM links l JOIN sites s ON s.id=l.site_id ORDER BY s.primary_domain`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string][]CertificateSite)
	for rows.Next() {
		var id string
		var site CertificateSite
		if err := rows.Scan(&id, &site.SiteID, &site.PrimaryDomain); err != nil {
			return nil, err
		}
		result[id] = append(result[id], site)
	}
	return result, rows.Err()
}
