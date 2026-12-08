// Package settings is a key/value store backed by the settings table: the
// instance root (Store, access.mode only) and each user's view (User, keys
// stored as u.<id>.<key>).
package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Store is the instance root of the settings table. It reads and writes the
// instance keys only (instanceKeys); every other setting belongs to a user
// and is reached through For.
type Store struct{ db *sql.DB }

func New(db *sql.DB) *Store { return &Store{db: db} }

// instanceKeys are the settings that belong to the instance, not to a user.
var instanceKeys = map[string]bool{"access.mode": true}

// ErrNoUser: a write through a view of no user (id <= 0).
var ErrNoUser = errors.New("settings: no user")

// ErrNotInstanceKey: the root store was asked for a per-user key.
var ErrNotInstanceKey = errors.New("settings: not an instance key")

func instanceKey(key string) error {
	if !instanceKeys[key] {
		return fmt.Errorf("%w: %q", ErrNotInstanceKey, key)
	}
	return nil
}

// Get returns the value of instance key key; ok is false when it is not
// set. Any other key is refused with ErrNotInstanceKey.
func (s *Store) Get(ctx context.Context, key string) (value string, ok bool, err error) {
	if err := instanceKey(key); err != nil {
		return "", false, err
	}
	return get(ctx, s.db, key)
}

// Set stores value for instance key key. Any other key is refused with
// ErrNotInstanceKey.
func (s *Store) Set(ctx context.Context, key, value string) error {
	if err := instanceKey(key); err != nil {
		return err
	}
	return set(ctx, s.db, key, value)
}

// For returns user userID's settings. A view of a user id <= 0 fails
// closed: it reads nothing and every write is refused with ErrNoUser.
func (s *Store) For(userID int64) *User { return &User{db: s.db, userID: userID} }

// User is one user's settings: every key is stored as UserKey(userID, key).
type User struct {
	db     *sql.DB
	userID int64
}

// UserID is the user the view belongs to.
func (s *User) UserID() int64 { return s.userID }

// UserKey is the stored settings key of user userID's key: "u.<id>.<key>".
func UserKey(userID int64, key string) string {
	return "u." + strconv.FormatInt(userID, 10) + "." + key
}

// key is the stored key of the user's key.
func (s *User) key(key string) string { return UserKey(s.userID, key) }

// Get returns the user's value for key; ok is false when the key is not set.
func (s *User) Get(ctx context.Context, key string) (value string, ok bool, err error) {
	if s.userID <= 0 {
		return "", false, nil
	}
	return get(ctx, s.db, s.key(key))
}

// writable refuses a write through a view of no user.
func (s *User) writable() error {
	if s.userID <= 0 {
		return ErrNoUser
	}
	return nil
}

// Set stores the user's value for key, overwriting any existing value.
func (s *User) Set(ctx context.Context, key, value string) error {
	if err := s.writable(); err != nil {
		return err
	}
	return s.put(ctx, s.db, key, value)
}

// put stores the user's value for key through ex, in one statement that
// writes only while the user's row exists: a write for a user that is gone
// (deleted, its settings purged) or never was is refused with ErrNoUser and
// leaves no row behind.
func (s *User) put(ctx context.Context, ex interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}, key, value string) error {
	res, err := ex.ExecContext(ctx,
		`INSERT INTO settings(key, value) SELECT ?, ? WHERE EXISTS (SELECT 1 FROM users WHERE id = ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, s.key(key), value, s.userID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%w: user %d is gone", ErrNoUser, s.userID)
	}
	return nil
}

func get(ctx context.Context, db *sql.DB, key string) (value string, ok bool, err error) {
	err = db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func set(ctx context.Context, db *sql.DB, key, value string) error {
	_, err := db.ExecContext(ctx,
		`INSERT INTO settings(key, value) VALUES(?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// titleLangKey is the settings key holding a plugin's title language.
func titleLangKey(id string) string { return "plugin." + id + ".title_lang" }

// TitleLang returns the title language chosen for plugin id, or "" when none
// is stored (or it is unreadable): the caller then uses the plugin's default.
func (s *User) TitleLang(ctx context.Context, id string) string {
	v, ok, err := s.Get(ctx, titleLangKey(id))
	if err != nil {
		log.Printf("settings: read %s: %v (using the plugin default)", titleLangKey(id), err)
		return ""
	}
	if !ok {
		return ""
	}
	return v
}

// SetTitleLang stores the title language of plugin id. The caller checks it
// against the languages the plugin offers.
func (s *User) SetTitleLang(ctx context.Context, id, lang string) error {
	return s.Set(ctx, titleLangKey(id), lang)
}

// KnownLanguages returns the distinct language tags found in the stored
// titles of plugin id's items, sorted. A plugin's settings page offers them
// next to the languages its manifest declares.
func (s *User) KnownLanguages(ctx context.Context, pluginID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT t.lang FROM item_titles t JOIN items i ON i.id = t.item_id
		WHERE i.user_id = ? AND i.plugin_id = ? ORDER BY t.lang`, s.userID, pluginID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// columnsKey is the settings key holding the visible table columns of a
// plugin's kind.
func columnsKey(id, kind string) string { return "plugin." + id + ".columns." + kind }

// importKey is the settings key of one importer option (mode, account or
// schedule).
func importKey(id, importer, field string) string {
	return "plugin." + id + ".import." + importer + "." + field
}

// ImportMode returns the stored import mode of an importer ("skip", "newer",
// "always"; "" when none is stored).
func (s *User) ImportMode(ctx context.Context, id, importer string) string {
	v, _, err := s.Get(ctx, importKey(id, importer, "mode"))
	if err != nil {
		log.Printf("settings: read import mode %s/%s: %v", id, importer, err)
		return ""
	}
	return v
}

// SetImportMode stores the import mode of an importer (the caller checks it).
func (s *User) SetImportMode(ctx context.Context, id, importer, mode string) error {
	return s.Set(ctx, importKey(id, importer, "mode"), mode)
}

// ImportAccount returns the stored account name of an account importer.
func (s *User) ImportAccount(ctx context.Context, id, importer string) string {
	v, _, err := s.Get(ctx, importKey(id, importer, "account"))
	if err != nil {
		log.Printf("settings: read import account %s/%s: %v", id, importer, err)
		return ""
	}
	return v
}

// SetImportAccount stores the account name of an account importer.
func (s *User) SetImportAccount(ctx context.Context, id, importer, account string) error {
	return s.Set(ctx, importKey(id, importer, "account"), account)
}

// ImportSchedule returns the stored schedule of an account importer ("",
// "off", "daily" or "weekly").
func (s *User) ImportSchedule(ctx context.Context, id, importer string) string {
	v, _, err := s.Get(ctx, importKey(id, importer, "schedule"))
	if err != nil {
		log.Printf("settings: read import schedule %s/%s: %v", id, importer, err)
		return ""
	}
	return v
}

// SetImportSchedule stores the schedule of an account importer (the caller
// checks it).
func (s *User) SetImportSchedule(ctx context.Context, id, importer, schedule string) error {
	return s.Set(ctx, importKey(id, importer, "schedule"), schedule)
}

// DefaultIdleDays is a plugin's idle cutoff when none is stored, and
// MaxIdleDays the largest one accepted (0 turns the rule off).
const (
	DefaultIdleDays = 30
	MaxIdleDays     = 3650
)

// idleDaysKey is the settings key of a plugin's idle cutoff in days.
func idleDaysKey(id string) string { return "plugin." + id + ".idle_days" }

// IdleDays is plugin id's idle cutoff in days (0: off). Nothing stored, an
// unreadable setting or a stored value that is not an integer from 0 to
// MaxIdleDays is DefaultIdleDays.
func (s *User) IdleDays(ctx context.Context, id string) int {
	v, ok, err := s.Get(ctx, idleDaysKey(id))
	if err != nil {
		log.Printf("settings: read idle days %s: %v", id, err)
		return DefaultIdleDays
	}
	if !ok {
		return DefaultIdleDays
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > MaxIdleDays {
		return DefaultIdleDays
	}
	return n
}

// SetIdleDays stores plugin id's idle cutoff; a value outside 0 to
// MaxIdleDays is refused.
func (s *User) SetIdleDays(ctx context.Context, id string, days int) error {
	if days < 0 || days > MaxIdleDays {
		return fmt.Errorf("settings: idle days %d outside 0 to %d", days, MaxIdleDays)
	}
	return s.Set(ctx, idleDaysKey(id), strconv.Itoa(days))
}

// hideAdultKey is the settings key of a plugin's "hide adult items" choice.
func hideAdultKey(id string) string { return "plugin." + id + ".hide_adult" }

// HideAdult reports whether plugin id hides its adult items ("1" stored).
// Nothing stored or an unreadable setting is off.
func (s *User) HideAdult(ctx context.Context, id string) bool {
	v, ok, err := s.Get(ctx, hideAdultKey(id))
	if err != nil {
		log.Printf("settings: read %s: %v (showing every item)", hideAdultKey(id), err)
		return false
	}
	return ok && v == "1"
}

// SetHideAdult stores plugin id's "hide adult items" choice ("1" or "0").
func (s *User) SetHideAdult(ctx context.Context, id string, on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	return s.Set(ctx, hideAdultKey(id), v)
}

// homeViewKey and homeStatusesKey are the settings keys holding a plugin's
// home list configuration: the view its list opens in and the status it
// opens with.
func homeViewKey(id string) string     { return "plugin." + id + ".home.view" }
func homeStatusesKey(id string) string { return "plugin." + id + ".home.statuses" }

// HomeView returns the view the plugin's list opens in, "cards" or "table".
// Nothing stored (or unreadable) means "cards".
func (s *User) HomeView(ctx context.Context, id string) string {
	v, ok, err := s.Get(ctx, homeViewKey(id))
	if err != nil {
		log.Printf("settings: read %s: %v (using cards)", homeViewKey(id), err)
		return "cards"
	}
	if !ok || (v != "cards" && v != "table") {
		return "cards"
	}
	return v
}

// SetHomeView stores the view the plugin's list opens in. The caller checks
// the value ("cards" or "table").
func (s *User) SetHomeView(ctx context.Context, id, view string) error {
	return s.Set(ctx, homeViewKey(id), view)
}

// HomeStatuses returns the status class the plugin's list opens with, ""
// for every status. The caller validates the value against the core
// statuses (it is stored checked).
func (s *User) HomeStatuses(ctx context.Context, id string) string {
	v, ok, err := s.Get(ctx, homeStatusesKey(id))
	if err != nil {
		log.Printf("settings: read %s: %v (using every status)", homeStatusesKey(id), err)
		return ""
	}
	if !ok {
		return ""
	}
	return v
}

// SetHomeStatuses stores the status class the plugin's list opens with (""
// for every status). The caller checks the value.
func (s *User) SetHomeStatuses(ctx context.Context, id, status string) error {
	return s.Set(ctx, homeStatusesKey(id), status)
}

// Columns returns the visible table columns chosen for kind of plugin id, in
// order (stored as a JSON list of column keys). ok is false when nothing is
// stored or the value is not a JSON list of strings: the kind's defaults
// apply. The caller checks the keys against the columns the kind offers.
func (s *User) Columns(ctx context.Context, id, kind string) (keys []string, ok bool) {
	v, found, err := s.Get(ctx, columnsKey(id, kind))
	if err != nil {
		log.Printf("settings: read %s: %v (using the defaults)", columnsKey(id, kind), err)
		return nil, false
	}
	if !found {
		return nil, false
	}
	if err := json.Unmarshal([]byte(v), &keys); err != nil || keys == nil {
		log.Printf("settings: %s is not a list of column keys (using the defaults)", columnsKey(id, kind))
		return nil, false
	}
	return keys, true
}

// SetColumns stores the visible table columns of kind of plugin id (an empty
// list shows the title only). The caller has checked the keys.
func (s *User) SetColumns(ctx context.Context, id, kind string, keys []string) error {
	if keys == nil {
		keys = []string{}
	}
	b, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	return s.Set(ctx, columnsKey(id, kind), string(b))
}

// ResetColumns removes the column choice of kind of plugin id (back to the
// kind's defaults).
func (s *User) ResetColumns(ctx context.Context, id, kind string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, s.key(columnsKey(id, kind)))
	return err
}

// enabledKey is the settings key holding a plugin's enabled flag.
func enabledKey(id string) string { return "plugin." + id + ".enabled" }

// IsEnabled reports whether plugin id is switched on. A missing (or
// unrecognised) value means "use def", the manifest default. It implements
// plugin.EnabledStore.
func (s *User) IsEnabled(ctx context.Context, id string, def bool) (bool, error) {
	v, ok, err := s.Get(ctx, enabledKey(id))
	if err != nil {
		log.Printf("settings: read %s: %v (using default %v)", enabledKey(id), err, def)
		return def, err
	}
	switch {
	case !ok:
		return def, nil
	case v == "1":
		return true, nil
	case v == "0":
		return false, nil
	}
	return def, nil
}

// SetEnabled stores the plugin's enabled flag as "1" or "0".
func (s *User) SetEnabled(ctx context.Context, id string, on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	return s.Set(ctx, enabledKey(id), v)
}

// sourceFieldKey is the settings key holding one named credential field of
// source id.
func sourceFieldKey(id, field string) string { return "source." + id + "." + field }

// SourceKeyField returns the stored value of field of source id, "" when none
// is set. A read failure is returned, so the caller can tell it from an unset
// field. Values are trimmed only when written (SetSourceKeyField,
// SetSourceKeyFields); a read returns the stored value unchanged.
func (s *User) SourceKeyField(ctx context.Context, sourceID, field string) (string, error) {
	v, _, err := s.Get(ctx, sourceFieldKey(sourceID, field))
	return v, err
}

// SetSourceKeyField stores the value of field of source id, without
// surrounding white space.
func (s *User) SetSourceKeyField(ctx context.Context, sourceID, field, value string) error {
	return s.Set(ctx, sourceFieldKey(sourceID, field), strings.TrimSpace(value))
}

// SetSourceKeyFields stores every field of source id given in values (field
// name -> value, each without surrounding white space) in one transaction:
// either all are saved or, on a failure, none and the old values stay.
func (s *User) SetSourceKeyFields(ctx context.Context, sourceID string, values map[string]string) error {
	if err := s.writable(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, field := range slices.Sorted(maps.Keys(values)) {
		if err := s.put(ctx, tx, sourceFieldKey(sourceID, field), strings.TrimSpace(values[field])); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ClearSourceKeys removes every stored field of source id, the single-key
// field "key" included; other sources are untouched. Only an undotted field
// directly under the prefix is removed (field names are slugs), so clearing
// "a" never touches the fields of a source "a.b". An empty or dotted id, which
// no source can have, is refused.
func (s *User) ClearSourceKeys(ctx context.Context, sourceID string) error {
	if sourceID == "" || strings.Contains(sourceID, ".") {
		return fmt.Errorf("settings: clear source keys: invalid source id %q", sourceID)
	}
	prefix := s.key(sourceFieldKey(sourceID, ""))
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM settings WHERE substr(key, 1, length(?1)) = ?1
		 AND instr(substr(key, length(?1) + 1), '.') = 0`, prefix)
	return err
}

// SourceKey returns the stored API key of source id, "" when none is set. A
// read failure is returned, so the caller can tell it from an unset key.
func (s *User) SourceKey(ctx context.Context, sourceID string) (string, error) {
	return s.SourceKeyField(ctx, sourceID, "key")
}

// SetSourceKey stores the API key of source id, without surrounding white
// space.
func (s *User) SetSourceKey(ctx context.Context, sourceID, key string) error {
	return s.SetSourceKeyField(ctx, sourceID, "key", key)
}

// ClearSourceKey removes the API key of source id.
func (s *User) ClearSourceKey(ctx context.Context, sourceID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, s.key(sourceFieldKey(sourceID, "key")))
	return err
}

// KeyTimeZone is the settings key of the owner's time zone (an IANA name).
const KeyTimeZone = "time_zone"

// ValidTimeZone reports whether name is an IANA zone name time.LoadLocation
// knows, in the strict form of the zone database: "UTC" or a name with a
// slash, at most 64 characters of [A-Za-z0-9_+-/], no leading slash or "..".
// "" and "Local" are not names (the server's own zone is chosen with
// the TZ environment variable, which is the default).
func ValidTimeZone(name string) bool {
	if !timeZoneSyntax(name) {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}

// timeZoneSyntax is the name check ValidTimeZone runs before it asks the zone
// database, so no file path or odd name ever reaches time.LoadLocation.
func timeZoneSyntax(name string) bool {
	if name == "" || len(name) > 64 || (name != "UTC" && !strings.Contains(name, "/")) {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '+' || c == '-' || c == '/') {
			return false
		}
	}
	return name[0] != '/' && !strings.Contains(name, "..")
}

// StoredTimeZone is the zone the owner stored, "" when none (or an invalid
// one, which is never used).
func (s *User) StoredTimeZone(ctx context.Context) (string, error) {
	v, ok, err := s.Get(ctx, KeyTimeZone)
	if err != nil || !ok || !ValidTimeZone(v) {
		return "", err
	}
	return v, nil
}

// SetTimeZone stores the zone name; "" removes it (back to the default). An
// invalid name is refused.
func (s *User) SetTimeZone(ctx context.Context, name string) error {
	if name == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, s.key(KeyTimeZone))
		return err
	}
	if !ValidTimeZone(name) {
		return fmt.Errorf("settings: %q is not a time zone", name)
	}
	return s.Set(ctx, KeyTimeZone, name)
}

// DefaultTimeZone is the zone used when none is stored: the TZ environment
// variable when it names a valid zone, else UTC.
func DefaultTimeZone() string {
	if tz := os.Getenv("TZ"); ValidTimeZone(tz) {
		return tz
	}
	return "UTC"
}

// TimeZoneName is the effective zone name: the stored one, else the default.
// An unreadable setting falls back to the default.
func (s *User) TimeZoneName(ctx context.Context) string {
	stored, err := s.StoredTimeZone(ctx)
	if err != nil {
		log.Printf("settings: read %s: %v (using the default zone)", KeyTimeZone, err)
	}
	if stored != "" {
		return stored
	}
	return DefaultTimeZone()
}

// TimeLocation is the effective zone as a location (never nil).
func (s *User) TimeLocation(ctx context.Context) *time.Location {
	loc, err := time.LoadLocation(s.TimeZoneName(ctx))
	if err != nil {
		return time.UTC
	}
	return loc
}

// KeyListPaging is the settings key of how the list pages load their rows:
// ListPagingScroll (load more while scrolling, the default) or
// ListPagingPages (split into pages with Previous and Next).
const KeyListPaging = "list_paging"

// The values of KeyListPaging.
const (
	ListPagingScroll = "scroll"
	ListPagingPages  = "pages"
)

// ValidListPaging reports whether v is a value of KeyListPaging.
func ValidListPaging(v string) bool { return v == ListPagingScroll || v == ListPagingPages }

// ListPaging is the stored list paging; unset, unreadable or not a mode
// means ListPagingScroll.
func (s *User) ListPaging(ctx context.Context) string {
	v, ok, err := s.Get(ctx, KeyListPaging)
	if err != nil {
		log.Printf("settings: read %s: %v (loading more while scrolling)", KeyListPaging, err)
	}
	if !ok || !ValidListPaging(v) {
		return ListPagingScroll
	}
	return v
}

// StoredListPaging is the list paging the owner stored, "" when none (or a
// value that is no mode, which is never used).
func (s *User) StoredListPaging(ctx context.Context) (string, error) {
	v, ok, err := s.Get(ctx, KeyListPaging)
	if err != nil || !ok || !ValidListPaging(v) {
		return "", err
	}
	return v, nil
}

// SetListPaging stores the list paging; anything but a mode is refused.
func (s *User) SetListPaging(ctx context.Context, v string) error {
	if !ValidListPaging(v) {
		return fmt.Errorf("settings: %q is not a list paging", v)
	}
	return s.Set(ctx, KeyListPaging, v)
}

// Backup targets accepted by BackupConfig.Target ("" is local only).
const (
	BackupTargetWebDAV = "webdav"
	BackupTargetS3     = "s3"
)

// Backup upload states of BackupState.Upload ("" is none yet).
const (
	BackupUploadOK      = "ok"
	BackupUploadFailed  = "failed"
	BackupUploadPending = "pending"
)

const (
	// DefaultBackupKeep is how many backups are kept when nothing is set.
	DefaultBackupKeep = 7
	// MaxBackupKeep is the largest accepted retention count.
	MaxBackupKeep = 365

	keyBackupConfig = "backup.config"
	keyBackupState  = "backup.state"
	maxBackupText   = 512
)

// BackupConfig is the schedule, retention and upload target of the automatic
// backups. Secrets (target passwords, the S3 secret key, the encryption
// password) are not part of it; see BackupSecret.
type BackupConfig struct {
	Enabled     bool
	Weekly      bool // false: daily
	Weekday     time.Weekday
	Hour        int
	Minute      int
	Keep        int
	Target      string // "", "webdav" or "s3"
	WebDAVURL   string
	WebDAVUser  string
	S3Endpoint  string
	S3Region    string
	S3Bucket    string
	S3Prefix    string
	S3AccessKey string
	S3PathStyle bool
	AllowHTTP   bool // permit http:// to a private or loopback address
}

// BackupState is what the last automatic backup run left behind.
type BackupState struct {
	LastRun       time.Time
	LastFile      string
	LastSize      int64
	LastError     string
	Upload        string // "", "ok", "failed" or "pending"
	UploadError   string
	PendingUpload string
}

// BackupConfig returns the stored backup configuration, or the defaults (off,
// keep 7) when none is stored. A stored value that cannot be read is an error.
func (s *User) BackupConfig(ctx context.Context) (BackupConfig, error) {
	c := BackupConfig{Keep: DefaultBackupKeep}
	v, ok, err := s.Get(ctx, keyBackupConfig)
	if err != nil {
		return c, err
	}
	if !ok {
		return c, nil
	}
	if err := json.Unmarshal([]byte(v), &c); err != nil {
		return BackupConfig{Keep: DefaultBackupKeep}, fmt.Errorf("settings: read backup config: %w", err)
	}
	return c, nil
}

// SetBackupConfig validates and stores c. Refused: a Keep outside 1 to 365, an
// Hour outside 0 to 23, a Minute outside 0 to 59, a Weekday outside Sunday to
// Saturday, an unknown Target, text with control characters or newlines, and
// a WebDAV or S3 URL that is not https. A plain http:// URL is accepted only
// with AllowHTTP and only when its host is private: a loopback, private or
// link-local IP literal, or a name that is "localhost" or ends in ".local",
// ".lan" or ".home.arpa". Names are not resolved.
func (s *User) SetBackupConfig(ctx context.Context, c BackupConfig) error {
	if err := validateBackupConfig(c); err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return s.Set(ctx, keyBackupConfig, string(b))
}

func validateBackupConfig(c BackupConfig) error {
	switch {
	case c.Keep < 1 || c.Keep > MaxBackupKeep:
		return fmt.Errorf("settings: backup keep %d outside 1 to %d", c.Keep, MaxBackupKeep)
	case c.Hour < 0 || c.Hour > 23:
		return fmt.Errorf("settings: backup hour %d outside 0 to 23", c.Hour)
	case c.Minute < 0 || c.Minute > 59:
		return fmt.Errorf("settings: backup minute %d outside 0 to 59", c.Minute)
	case c.Weekday < time.Sunday || c.Weekday > time.Saturday:
		return fmt.Errorf("settings: backup weekday %d invalid", int(c.Weekday))
	}
	switch c.Target {
	case "", BackupTargetWebDAV, BackupTargetS3:
	default:
		return fmt.Errorf("settings: unknown backup target %q", c.Target)
	}
	for name, v := range map[string]string{
		"webdav user": c.WebDAVUser, "s3 region": c.S3Region, "s3 bucket": c.S3Bucket,
		"s3 prefix": c.S3Prefix, "s3 access key": c.S3AccessKey,
	} {
		if err := backupText(name, v); err != nil {
			return err
		}
	}
	for name, v := range map[string]string{"webdav url": c.WebDAVURL, "s3 endpoint": c.S3Endpoint} {
		if err := backupURL(name, v, c.AllowHTTP); err != nil {
			return err
		}
	}
	return nil
}

// backupText refuses text that is too long, not valid UTF-8, or contains a
// control character (a newline included).
func backupText(name, v string) error {
	if len(v) > maxBackupText || !utf8.ValidString(v) {
		return fmt.Errorf("settings: backup %s is invalid", name)
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return fmt.Errorf("settings: backup %s contains a control character", name)
		}
	}
	return nil
}

// ValidBackupURL reports whether SetBackupConfig accepts v as a WebDAV URL
// or S3 endpoint with the given AllowHTTP ("" is accepted: not set).
func ValidBackupURL(v string, allowHTTP bool) bool {
	return backupURL("url", v, allowHTTP) == nil
}

func backupURL(name, v string, allowHTTP bool) error {
	if v == "" {
		return nil
	}
	if err := backupText(name, v); err != nil {
		return err
	}
	u, err := url.Parse(v)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return fmt.Errorf("settings: backup %s is not a valid URL without credentials", name)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if allowHTTP && privateHost(u.Hostname()) {
			return nil
		}
		return fmt.Errorf("settings: backup %s must be https (http only to a private address with plain http allowed)", name)
	}
	return fmt.Errorf("settings: backup %s must be https", name)
}

// privateHost reports whether host is a loopback, private or link-local IP
// literal, or a name that is "localhost" or ends in ".local", ".lan" or
// ".home.arpa".
func privateHost(host string) bool {
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
	}
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	return h == "localhost" || strings.HasSuffix(h, ".local") ||
		strings.HasSuffix(h, ".lan") || strings.HasSuffix(h, ".home.arpa")
}

// backupSecretKey is the settings key of a backup secret; field must be one of
// "webdav_password", "s3_secret_key" or "password".
func backupSecretKey(field string) (string, error) {
	switch field {
	case "webdav_password", "s3_secret_key", "password":
		return "backup.secret." + field, nil
	}
	return "", fmt.Errorf("settings: unknown backup secret %q", field)
}

// BackupSecret returns the stored backup secret field, "" when unset.
func (s *User) BackupSecret(ctx context.Context, field string) (string, error) {
	k, err := backupSecretKey(field)
	if err != nil {
		return "", err
	}
	v, _, err := s.Get(ctx, k)
	return v, err
}

// SetBackupSecret stores the backup secret field without surrounding white
// space.
func (s *User) SetBackupSecret(ctx context.Context, field, value string) error {
	k, err := backupSecretKey(field)
	if err != nil {
		return err
	}
	return s.Set(ctx, k, strings.TrimSpace(value))
}

// SetBackupTarget validates and stores c together with the non-empty
// secrets (field name -> value, each stored without surrounding white space;
// an empty value keeps the stored secret) in one transaction: either all are
// saved or, on a failure, none and the old values stay. A target never gets
// a new host with the old secret, or a new secret with the old host.
func (s *User) SetBackupTarget(ctx context.Context, c BackupConfig, secrets map[string]string) error {
	if err := validateBackupConfig(c); err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return s.setWithSecrets(ctx, keyBackupConfig, string(b), secrets, backupSecretKey)
}

// setWithSecrets stores value under key together with the non-empty secrets
// (field name -> value, keyed by secretKey, each without surrounding white
// space) in one transaction: all or, on a failure, none.
func (s *User) setWithSecrets(ctx context.Context, key, value string, secrets map[string]string, secretKey func(string) (string, error)) error {
	if err := s.writable(); err != nil {
		return err
	}
	rows := map[string]string{key: value}
	for field, v := range secrets {
		k, err := secretKey(field)
		if err != nil {
			return err
		}
		if v = strings.TrimSpace(v); v != "" {
			rows[k] = v
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, k := range slices.Sorted(maps.Keys(rows)) {
		if err := s.put(ctx, tx, k, rows[k]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ClearBackupSecret removes the backup secret field.
func (s *User) ClearBackupSecret(ctx context.Context, field string) error {
	k, err := backupSecretKey(field)
	if err != nil {
		return err
	}
	return s.remove(ctx, k)
}

// remove deletes key.
func (s *User) remove(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, s.key(key))
	return err
}

// BackupState returns the stored state of the last backup run (zero when none).
func (s *User) BackupState(ctx context.Context) (BackupState, error) {
	var st BackupState
	v, ok, err := s.Get(ctx, keyBackupState)
	if err != nil || !ok {
		return st, err
	}
	if err := json.Unmarshal([]byte(v), &st); err != nil {
		return BackupState{}, fmt.Errorf("settings: read backup state: %w", err)
	}
	return st, nil
}

// SetBackupState stores st.
func (s *User) SetBackupState(ctx context.Context, st BackupState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return s.Set(ctx, keyBackupState, string(b))
}

const keyCoverSweep = "covers.sweep"

// CoverSweepState is the result of the last sweep of unused images.
type CoverSweepState struct {
	At      time.Time
	Removed int
	Bytes   int64
	Error   string
}

// CoverSweep returns the stored result of the last sweep (zero when none).
func (s *User) CoverSweep(ctx context.Context) (CoverSweepState, error) {
	var st CoverSweepState
	v, ok, err := s.Get(ctx, keyCoverSweep)
	if err != nil || !ok {
		return st, err
	}
	if err := json.Unmarshal([]byte(v), &st); err != nil {
		return CoverSweepState{}, fmt.Errorf("settings: read image sweep state: %w", err)
	}
	return st, nil
}

// SetCoverSweep stores st.
func (s *User) SetCoverSweep(ctx context.Context, st CoverSweepState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return s.Set(ctx, keyCoverSweep, string(b))
}

// Notification targets accepted by NotifyConfig.Target ("" is none).
const (
	NotifyTargetGotify  = "gotify"
	NotifyTargetNtfy    = "ntfy"
	NotifyTargetWebhook = "webhook"
)

const (
	// MaxGotifyPriority is the highest Gotify priority (0 is the
	// application's default).
	MaxGotifyPriority = 10
	// MaxNtfyPriority is the highest ntfy priority (0 is the server's
	// default).
	MaxNtfyPriority = 5

	keyNotifyConfig = "notify.config"
)

// NotifyConfig is the notification target and the type switches. Each
// target type keeps its own fields, so switching the type keeps the other
// type's values. Secrets (the Gotify and ntfy tokens, the webhook secret)
// are not part of it; see NotifySecret.
type NotifyConfig struct {
	Target         string // "", "gotify", "ntfy" or "webhook"
	GotifyURL      string
	GotifyPriority int // 0 (default) to 10
	NtfyURL        string
	NtfyTopic      string
	NtfyPriority   int // 0 (default) to 5
	WebhookURL     string
	AllowHTTP      bool // permit http:// to a private or loopback address
	// the type switches
	Release, Import, Sync, Backup, Sequel bool
	// ReleaseSince is when releases started to count: the first saved
	// target, or the Release switch turned on.
	ReleaseSince time.Time
}

// DefaultNotifyConfig is the configuration when none is stored: no target,
// every type switched on (so a first target sends them all).
func DefaultNotifyConfig() NotifyConfig {
	return NotifyConfig{Release: true, Import: true, Sync: true, Backup: true, Sequel: true}
}

// NotifyConfig returns the stored notification configuration, or
// DefaultNotifyConfig when none is stored. A stored value that cannot be
// read is an error.
func (s *User) NotifyConfig(ctx context.Context) (NotifyConfig, error) {
	c := DefaultNotifyConfig()
	v, ok, err := s.Get(ctx, keyNotifyConfig)
	if err != nil || !ok {
		return c, err
	}
	if err := json.Unmarshal([]byte(v), &c); err != nil {
		return DefaultNotifyConfig(), fmt.Errorf("settings: read notification config: %w", err)
	}
	return c, nil
}

// SetNotifyConfig validates and stores c. Refused: an unknown Target, a
// priority out of range, an ntfy topic other than 1 to 64 letters, digits,
// "-" or "_", and URLs refused by ValidBackupURL (https only; http only to a
// private address with AllowHTTP).
func (s *User) SetNotifyConfig(ctx context.Context, c NotifyConfig) error {
	b, err := marshalNotifyConfig(c)
	if err != nil {
		return err
	}
	return s.Set(ctx, keyNotifyConfig, b)
}

// SetNotifyTarget validates and stores c together with the non-empty
// secrets (field name -> value, each without surrounding white space; an
// empty value keeps the stored secret) in one transaction, as
// SetBackupTarget: a target never gets a new host with the old secret.
func (s *User) SetNotifyTarget(ctx context.Context, c NotifyConfig, secrets map[string]string) error {
	b, err := marshalNotifyConfig(c)
	if err != nil {
		return err
	}
	return s.setWithSecrets(ctx, keyNotifyConfig, b, secrets, notifySecretKey)
}

func marshalNotifyConfig(c NotifyConfig) (string, error) {
	if err := validateNotifyConfig(c); err != nil {
		return "", err
	}
	b, err := json.Marshal(c)
	return string(b), err
}

func validateNotifyConfig(c NotifyConfig) error {
	switch c.Target {
	case "", NotifyTargetGotify, NotifyTargetNtfy, NotifyTargetWebhook:
	default:
		return fmt.Errorf("settings: unknown notification target %q", c.Target)
	}
	switch {
	case c.GotifyPriority < 0 || c.GotifyPriority > MaxGotifyPriority:
		return fmt.Errorf("settings: Gotify priority %d outside 0 to %d", c.GotifyPriority, MaxGotifyPriority)
	case c.NtfyPriority < 0 || c.NtfyPriority > MaxNtfyPriority:
		return fmt.Errorf("settings: ntfy priority %d outside 0 to %d", c.NtfyPriority, MaxNtfyPriority)
	case c.NtfyTopic != "" && !ValidNtfyTopic(c.NtfyTopic):
		return errors.New("settings: invalid ntfy topic")
	}
	for name, v := range map[string]string{"Gotify url": c.GotifyURL, "ntfy url": c.NtfyURL, "webhook url": c.WebhookURL} {
		if !ValidBackupURL(v, c.AllowHTTP) {
			return fmt.Errorf("settings: notification %s must be https (http only to a private address with plain http allowed)", name)
		}
	}
	return nil
}

// ValidNtfyTopic reports whether v is an ntfy topic name: 1 to 64 ASCII
// letters, digits, "-" or "_".
func ValidNtfyTopic(v string) bool {
	if v == "" || len(v) > 64 {
		return false
	}
	for _, r := range v {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// keyReleaseWatermark holds the time of the last release check. It is kept
// apart from notify.config, which the settings forms rewrite as a whole.
const keyReleaseWatermark = "notify.release_watermark"

// ReleaseWatermark returns the time of the last release check; ok is false
// before the first check. An unreadable stored value is an error.
func (s *User) ReleaseWatermark(ctx context.Context) (t time.Time, ok bool, err error) {
	v, ok, err := s.Get(ctx, keyReleaseWatermark)
	if err != nil || !ok {
		return time.Time{}, false, err
	}
	t, err = time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("settings: read release watermark: %w", err)
	}
	return t, true, nil
}

// SetReleaseWatermark stores the time of the last release check.
func (s *User) SetReleaseWatermark(ctx context.Context, t time.Time) error {
	return s.Set(ctx, keyReleaseWatermark, t.UTC().Format(time.RFC3339Nano))
}

// notifySecretKey is the settings key of a notification secret; field must
// be "gotify_token", "ntfy_token" or "webhook_secret".
func notifySecretKey(field string) (string, error) {
	switch field {
	case "gotify_token", "ntfy_token", "webhook_secret":
		return "notify.secret." + field, nil
	}
	return "", fmt.Errorf("settings: unknown notification secret %q", field)
}

// NotifySecret returns the stored notification secret field, "" when unset.
func (s *User) NotifySecret(ctx context.Context, field string) (string, error) {
	k, err := notifySecretKey(field)
	if err != nil {
		return "", err
	}
	v, _, err := s.Get(ctx, k)
	return v, err
}

// ClearNotifySecret removes the notification secret field.
func (s *User) ClearNotifySecret(ctx context.Context, field string) error {
	k, err := notifySecretKey(field)
	if err != nil {
		return err
	}
	return s.remove(ctx, k)
}
