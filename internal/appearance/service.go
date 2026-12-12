package appearance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"sync"
)

// Settings keys (per user: the service reads them through a user's settings).
const (
	KeyPreset  = "appearance.preset"
	KeyPalette = "appearance.palette" // JSON object token -> #rrggbb, "" for none
	KeyFont    = "appearance.font"
	KeyScale   = "appearance.font_scale"
)

// Store is the part of settings.User the service needs.
type Store interface {
	Get(ctx context.Context, key string) (string, bool, error)
	Set(ctx context.Context, key, value string) error
}

// ErrInvalid wraps a refused setting; its message is meant for the user.
var ErrInvalid = errors.New("invalid")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Service reads and writes the appearance settings and keeps the rendered
// stylesheet in memory until a setting changes.
type Service struct {
	set   Store
	fonts *FontStore

	mu      sync.Mutex
	css     []byte
	res     Resolved // the effective appearance css was rendered from
	version string
}

// NewService returns a service over the settings store; fonts may be nil
// (no uploaded fonts). A nil store serves the defaults and refuses changes.
func NewService(set Store, fonts *FontStore) *Service {
	return &Service{set: set, fonts: fonts}
}

// Fonts returns the uploaded font store (nil when uploads are off).
func (s *Service) Fonts() *FontStore { return s.fonts }

// Config reads the stored settings as they are; Resolve applies the
// fallbacks. A read error is logged and the value treated as unset.
func (s *Service) Config(ctx context.Context) Config {
	c, _ := s.StoredConfig(ctx)
	return c
}

// StoredConfig is Config that also reports a read error (logged; the
// values read so far are returned). An invalid stored palette is not an
// error: it is ignored (logged).
func (s *Service) StoredConfig(ctx context.Context) (Config, error) {
	var c Config
	if s.set == nil {
		return c, nil
	}
	var first error
	get := func(key string) string {
		v, _, err := s.set.Get(ctx, key)
		if err != nil {
			log.Printf("appearance: read %s: %v (using the default)", key, err)
			if first == nil {
				first = err
			}
		}
		return v
	}
	c.Preset, c.Font, c.Scale = get(KeyPreset), get(KeyFont), get(KeyScale)
	if raw := get(KeyPalette); raw != "" {
		p, err := DecodePalette(raw)
		if err != nil {
			log.Printf("appearance: stored palette ignored: %v", err)
		} else {
			c.Palette = p
		}
	}
	return c, first
}

// Uploads lists the uploaded fonts (none when uploads are off or the list
// cannot be read, which is logged).
func (s *Service) Uploads(ctx context.Context) []Font {
	fs, _ := s.uploads(ctx)
	return fs
}

func (s *Service) uploads(ctx context.Context) ([]Font, error) {
	if s.fonts == nil {
		return nil, nil
	}
	fs, err := s.fonts.List(ctx)
	if err != nil {
		log.Printf("appearance: list fonts: %v", err)
		return nil, err
	}
	return fs, nil
}

// AddFont stores an uploaded font (see FontStore.Add).
func (s *Service) AddFont(ctx context.Context, name string, r io.Reader) (Font, bool, error) {
	if s.fonts == nil {
		return Font{}, false, errors.New("appearance: font uploads are off")
	}
	defer s.Invalidate()
	return s.fonts.Add(ctx, name, r)
}

// DeleteFont removes an uploaded font; when it is the app font, the app
// font goes back to the default first, so a deletion that fails after its
// row is gone never leaves the setting naming a deleted id (ids are reused:
// the next upload would silently become the app font). A failed reset stops
// the deletion.
func (s *Service) DeleteFont(ctx context.Context, id int64) error {
	if s.fonts == nil {
		return ErrNoFont
	}
	defer s.Invalidate()
	if s.set != nil {
		cur, _, err := s.set.Get(ctx, KeyFont)
		if err != nil {
			return err
		}
		if cur == uploadedID(id) {
			if err := s.set.Set(ctx, KeyFont, ""); err != nil {
				return err
			}
		}
	}
	return s.fonts.Delete(ctx, id)
}

// Resolved is the effective appearance.
func (s *Service) Resolved(ctx context.Context) Resolved {
	return Resolve(s.Config(ctx), s.Uploads(ctx))
}

// Stylesheet returns the CSS and its version (a hash of the content, so
// the versioned URL changes exactly when the CSS does). It is cached until
// a change, unless a read failed.
func (s *Service) Stylesheet(ctx context.Context) (css []byte, version string) {
	_, css, version = s.snapshot(ctx)
	return css, version
}

// Snapshot returns the effective appearance together with the version of the
// stylesheet rendered from that very state, so a file derived from the colours
// (an icon, the manifest) is cached under the version it was computed from
// even when a setting changes meanwhile.
func (s *Service) Snapshot(ctx context.Context) (res Resolved, version string) {
	res, _, version = s.snapshot(ctx)
	return res, version
}

func (s *Service) snapshot(ctx context.Context) (res Resolved, css []byte, version string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.css != nil {
		return s.res, s.css, s.version
	}
	c, err1 := s.StoredConfig(ctx)
	fonts, err2 := s.uploads(ctx)
	res = Resolve(c, fonts)
	css = CSS(c, fonts)
	sum := sha256.Sum256(css)
	version = hex.EncodeToString(sum[:8])
	if err1 == nil && err2 == nil {
		// kept only when everything was read: after a read error the
		// defaults are served but the next request reads again
		s.css, s.res, s.version = css, res, version
	}
	return res, css, version
}

// Invalidate drops the cached stylesheet (after any change, also one made
// behind the service's back such as a restore).
func (s *Service) Invalidate() {
	s.mu.Lock()
	s.css, s.res, s.version = nil, Resolved{}, ""
	s.mu.Unlock()
}

func (s *Service) write(ctx context.Context, kv ...string) error {
	if s.set == nil {
		return errors.New("appearance: no settings store")
	}
	defer s.Invalidate()
	for i := 0; i+1 < len(kv); i += 2 {
		if err := s.set.Set(ctx, kv[i], kv[i+1]); err != nil {
			return err
		}
	}
	return nil
}

// SetPreset chooses a preset and drops the edited palette.
func (s *Service) SetPreset(ctx context.Context, id string) error {
	if !ValidPreset(id) {
		return invalid("there is no colour preset %q", clip(id))
	}
	return s.write(ctx, KeyPreset, id, KeyPalette, "")
}

// SetPalette stores an edited palette (validated again here).
func (s *Service) SetPalette(ctx context.Context, p Palette) error {
	m, err := ParsePalette(p)
	if err != nil {
		return invalid("%v", err)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return s.write(ctx, KeyPalette, string(b))
}

// ResetPalette drops the edited palette (back to the preset's colours).
func (s *Service) ResetPalette(ctx context.Context) error {
	return s.write(ctx, KeyPalette, "")
}

// SetFont chooses the app font: a system stack, a bundled or an uploaded
// font.
func (s *Service) SetFont(ctx context.Context, id string) error {
	if _, ok := FontByID(id, s.Uploads(ctx)); !ok {
		return invalid("there is no font %q", clip(id))
	}
	return s.write(ctx, KeyFont, id)
}

// SetScale chooses the size step.
func (s *Service) SetScale(ctx context.Context, id string) error {
	if !ValidScale(id) {
		return invalid("there is no text size %q", clip(id))
	}
	return s.write(ctx, KeyScale, id)
}

// Services keeps one cached Service per user, each over that user's
// settings and fonts, so one user's change never touches another user's
// stylesheet or its version.
type Services struct {
	stores func(userID int64) Store
	fonts  *FontStore

	mu  sync.Mutex
	svc map[int64]*Service
}

// NewServices returns the per-user services. stores gives a user's
// settings (a nil func, or a nil Store, means the defaults only); fonts is
// the root font store (nil: uploads are off).
func NewServices(stores func(userID int64) Store, fonts *FontStore) *Services {
	return &Services{stores: stores, fonts: fonts, svc: map[int64]*Service{}}
}

// For returns user userID's service, cached until Forget. No user
// (userID <= 0) gets an uncached service over the defaults that refuses
// changes and has no fonts (fail closed).
func (s *Services) For(userID int64) *Service {
	if userID <= 0 {
		return NewService(nil, nil)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if svc, ok := s.svc[userID]; ok {
		return svc
	}
	var st Store
	if s.stores != nil {
		st = s.stores(userID)
	}
	var fonts *FontStore
	if s.fonts != nil {
		fonts = s.fonts.For(userID)
	}
	svc := NewService(st, fonts)
	s.svc[userID] = svc
	return svc
}

// Forget drops user userID's cached service (a deleted user); the next For
// builds a fresh one.
func (s *Services) Forget(userID int64) {
	s.mu.Lock()
	delete(s.svc, userID)
	s.mu.Unlock()
}

// Fonts returns the root font store (nil when uploads are off).
func (s *Services) Fonts() *FontStore { return s.fonts }
