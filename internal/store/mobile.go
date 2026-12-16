package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"time"

	"github.com/google/uuid"
)

type MobileStore interface {
	HomeStore
	EnrollDevice(context.Context, MobileEnrollment) (MobileGrant, error)
	AuthenticateMobile(ctx context.Context, issuer, token string, legacy bool) (MobileIdentity, error)
	RefreshMobile(ctx context.Context, issuer, token string, legacy bool) (MobileToken, error)
	CheckMobileDevice(ctx context.Context, owner int64, device, issuer string, legacy bool) error
	MobileDevices(context.Context, int64) ([]MobileDevice, error)
	RevokeDevice(ctx context.Context, owner int64, id string) error
	MobileLibrary(ctx context.Context, viewer int64, after string, limit int) ([]MobileTool, error)
}

var ErrMobileDenied = errors.New("device authorization expired or revoked")
var ErrDeviceLimit = errors.New("remove an old device and try again")

const (
	MobileApp         = "app"
	MobileWidget      = "widget"
	MobileTokenPrefix = "exmobile_"
)

type MobileDevice struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Created  int64  `json:"created"`
	LastUsed int64  `json:"last_used"`
	Expires  int64  `json:"expires"`
}

func (d MobileDevice) LastUse() string {
	return time.Unix(d.LastUsed, 0).UTC().Format("2 Jan 2006, 15:04 UTC")
}

// MobileIdentity comes only from an access-token lookup. Carry the digest
// into state transactions so a concurrent revoke or rotation wins there too.
type MobileIdentity struct {
	DeviceID   string
	OwnerID    int64
	Audience   string
	Issuer     string
	Legacy     bool
	AccessHash []byte
}

type MobileToken struct {
	Access       string `json:"access_token"`
	Refresh      string `json:"refresh_token"`
	AccessUntil  int64  `json:"access_until"`
	RefreshUntil int64  `json:"refresh_until"`
}

type MobileEnrollment struct {
	Issuer, Label string
	OwnerID       int64
	PairingCode   string
}

type MobileGrant struct {
	Device MobileDevice `json:"device"`
	App    MobileToken  `json:"app"`
	Widget MobileToken  `json:"widget"`
}

func mobileDigest(token string) []byte {
	hash := sha256.Sum256([]byte(token))
	return hash[:]
}

func newMobileSecret(kind string) string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return MobileTokenPrefix + kind + "_" + base64.RawURLEncoding.EncodeToString(b[:])
}

func (s *SQLiteStore) CreatePairingCode(ctx context.Context, issuer string) (string, error) {
	var bytes [10]byte
	_, _ = rand.Read(bytes[:])
	code := base32.StdEncoding.EncodeToString(bytes[:])
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO mobile_pairing(singleton,digest,issuer,expires)
 VALUES (1,?,?,unixepoch()+300)`, mobileDigest(code), issuer)
	if err != nil {
		return "", err
	}
	return code, nil
}

func (s *SQLiteStore) CancelPairing(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM mobile_pairing")
	return err
}

func issueMobileToken(ctx context.Context, tx *sql.Tx, device, audience string, now, expires int64) (MobileToken, error) {
	t := MobileToken{Access: newMobileSecret("access"), Refresh: newMobileSecret("refresh"),
		AccessUntil: min(now+900, expires), RefreshUntil: min(now+30*86400, expires)}
	_, err := tx.ExecContext(ctx, `INSERT INTO mobile_tokens(refresh_hash,access_hash,device_id,audience,access_until,refresh_until)
 VALUES (?,?,?,?,?,?)`, mobileDigest(t.Refresh), mobileDigest(t.Access), device, audience, t.AccessUntil, t.RefreshUntil)
	return t, err
}

func (s *SQLiteStore) EnrollDevice(ctx context.Context, enrollment MobileEnrollment) (MobileGrant, error) {
	var grant MobileGrant
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return grant, err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().Unix()
	if _, err = tx.ExecContext(ctx, "DELETE FROM mobile_devices WHERE expires<=?", now); err != nil {
		return grant, err
	}
	legacy := enrollment.PairingCode != ""
	if legacy {
		res, err := tx.ExecContext(ctx, `DELETE FROM mobile_pairing WHERE issuer=? AND digest=? AND expires>?
    AND NOT EXISTS(SELECT 1 FROM users)`, enrollment.Issuer, mobileDigest(enrollment.PairingCode), now)
		if err != nil {
			return grant, err
		}
		if n, _ := res.RowsAffected(); n != 1 || enrollment.OwnerID != 1 {
			return grant, ErrMobileDenied
		}
	} else {
		var enabled bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=? AND disabled_at IS NULL)", enrollment.OwnerID).Scan(&enabled); err != nil {
			return grant, err
		}
		if !enabled {
			return grant, ErrMobileDenied
		}
	}
	d := MobileDevice{ID: uuid.NewString(), Label: enrollment.Label, Created: now, LastUsed: now, Expires: now + 180*86400}
	res, err := tx.ExecContext(ctx, `INSERT INTO mobile_devices(id,owner_id,issuer,legacy,label,created,last_used,expires)
  SELECT ?1,?2,?3,?4,?5,?6,?6,?7 WHERE (SELECT count(*) FROM mobile_devices WHERE owner_id=?2)<32`,
		d.ID, enrollment.OwnerID, enrollment.Issuer, legacy, d.Label, now, d.Expires)
	if err != nil {
		return grant, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return grant, ErrDeviceLimit
	}
	grant.Device = d
	if grant.App, err = issueMobileToken(ctx, tx, d.ID, MobileApp, now, d.Expires); err != nil {
		return MobileGrant{}, err
	}
	if grant.Widget, err = issueMobileToken(ctx, tx, d.ID, MobileWidget, now, d.Expires); err != nil {
		return MobileGrant{}, err
	}
	return grant, tx.Commit()
}

const liveMobileDevice = `d.expires>unixepoch() AND
 ((d.legacy=0 AND EXISTS(SELECT 1 FROM users u WHERE u.id=d.owner_id AND u.disabled_at IS NULL))
 OR (d.legacy=1 AND d.owner_id=1 AND NOT EXISTS(SELECT 1 FROM users)))`

// Session credentials may outlive a short access token rotation. They
// still require the originating enrollment and its live foreground grant.
func (s *SQLiteStore) CheckMobileDevice(ctx context.Context, owner int64, device, issuer string, legacy bool) error {
	var ok bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mobile_devices d
        JOIN mobile_tokens t ON t.device_id=d.id
        WHERE d.owner_id=? AND d.id=? AND d.issuer=? AND d.legacy=? AND t.audience='app'
        AND t.access_hash IS NOT NULL AND t.refresh_until>unixepoch() AND `+liveMobileDevice+`)`, owner, device, issuer, legacy).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return ErrMobileDenied
	}
	return nil
}

func lookupMobile(ctx context.Context, q rowQueryer, issuer string, hash []byte, legacy bool) (MobileIdentity, error) {
	id := MobileIdentity{Issuer: issuer, Legacy: legacy, AccessHash: hash}
	err := q.QueryRowContext(ctx, `SELECT d.id,d.owner_id,t.audience FROM mobile_tokens t JOIN mobile_devices d ON t.device_id=d.id
 WHERE t.access_hash=? AND d.issuer=? AND d.legacy=? AND t.access_until>unixepoch() AND `+liveMobileDevice, hash, issuer, legacy).
		Scan(&id.DeviceID, &id.OwnerID, &id.Audience)
	if errors.Is(err, sql.ErrNoRows) {
		return id, ErrMobileDenied
	}
	return id, err
}

func (s *SQLiteStore) AuthenticateMobile(ctx context.Context, issuer, token string, legacy bool) (MobileIdentity, error) {
	id, err := lookupMobile(ctx, s.db, issuer, mobileDigest(token), legacy)
	if err != nil {
		return id, err
	}
	_, err = s.db.ExecContext(ctx, "UPDATE mobile_devices SET last_used=unixepoch() WHERE id=? AND last_used<unixepoch()-60", id.DeviceID)
	return id, err
}

func (s *SQLiteStore) RefreshMobile(ctx context.Context, issuer, token string, legacy bool) (MobileToken, error) {
	var next MobileToken
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return next, err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().Unix()
	if _, err = tx.ExecContext(ctx, "DELETE FROM mobile_tokens WHERE refresh_until<=?", now); err != nil {
		return next, err
	}
	hash := mobileDigest(token)
	var device, audience string
	var spent bool
	var expires int64
	err = tx.QueryRowContext(ctx, `SELECT d.id,t.audience,d.expires,t.access_hash IS NULL
  FROM mobile_tokens t JOIN mobile_devices d ON t.device_id=d.id
  WHERE t.refresh_hash=? AND d.issuer=? AND d.legacy=? AND `+liveMobileDevice, hash, issuer, legacy).
		Scan(&device, &audience, &expires, &spent)
	if errors.Is(err, sql.ErrNoRows) {
		return next, ErrMobileDenied
	}
	if err != nil {
		return next, err
	}
	if spent {
		// Replay of a used refresh secret invalidates the whole family.
		if _, err = tx.ExecContext(ctx, "DELETE FROM mobile_devices WHERE id=?", device); err != nil {
			return next, err
		}
		if err = tx.Commit(); err != nil {
			return next, err
		}
		return next, ErrMobileDenied
	}
	if _, err = tx.ExecContext(ctx, "UPDATE mobile_tokens SET access_hash=NULL WHERE refresh_hash=?", hash); err != nil {
		return next, err
	}
	if next, err = issueMobileToken(ctx, tx, device, audience, now, expires); err != nil {
		return next, err
	}
	return next, tx.Commit()
}

func (s *SQLiteStore) MobileDevices(ctx context.Context, owner int64) ([]MobileDevice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,label,created,last_used,expires FROM mobile_devices
  WHERE owner_id=? AND expires>unixepoch() ORDER BY last_used DESC,id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	devices := []MobileDevice{}
	for rows.Next() {
		var d MobileDevice
		if err = rows.Scan(&d.ID, &d.Label, &d.Created, &d.LastUsed, &d.Expires); err != nil {
			return nil, err
		}
		devices = append(devices, d)
	}
	return devices, rows.Err()
}

func (s *SQLiteStore) RevokeDevice(ctx context.Context, owner int64, id string) error {
	result, err := s.db.ExecContext(ctx, "DELETE FROM mobile_devices WHERE id=? AND owner_id=?", id, owner)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	return nil
}

type MobileTool struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	Role          string `json:"role"`
	HasHomeWidget bool   `json:"has_home_widget"`
}

func (s *SQLiteStore) MobileLibrary(ctx context.Context, viewer int64, after string, limit int) ([]MobileTool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.id,substr(a.title,1,256),
 CASE WHEN a.owner_id=?1 THEN 'owner' ELSE 'recipient' END,
 (SELECT home_blob_id!='' FROM artifact_versions v WHERE v.artifact_id=a.id ORDER BY seq DESC LIMIT 1)
 FROM artifacts a WHERE a.id>?2 AND
 (a.owner_id=?1 OR EXISTS(SELECT 1 FROM share_grants g WHERE g.artifact_id=a.id AND g.recipient_id=?1))
 ORDER BY a.id LIMIT ?3`, viewer, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tools := []MobileTool{}
	for rows.Next() {
		var t MobileTool
		if err = rows.Scan(&t.ID, &t.Title, &t.Role, &t.HasHomeWidget); err != nil {
			return nil, err
		}
		tools = append(tools, t)
	}
	return tools, rows.Err()
}
