// Package secrets is the agent's side of the admin vault
// (docs/AGENT_PAIRING_AND_SECRETS.md): it lists the secrets the agent is
// granted, reads their values and keeps them as files,
//
//	{dir}/{name}                       a symbolic link to .{name}.{version}
//	{dir}/.{name}.{version}/{key}      one file per value, mode 0600
//	{dir}/.{name}.{version}/.version   the version the files hold
//
// in directories of mode 0700. A version is written in full in its own
// directory, then the link is replaced by a rename and the previous
// directory removed, so a reader of {dir}/{name}/{key} sees every key of
// one version or of the next, never a mix. The link is relative: the
// directory reads the same wherever it is mounted. A plain {dir}/{name}
// directory, the layout before the link, is replaced at the next write;
// Sync writes it again for that.
//
// The calls go through an API, which is the admin API over NATS (natsapi)
// or over HTTPS with the agent's JWT as bearer; the package knows only the
// paths. Rotations arrive on RotatedSubject over NATS, or are found by
// polling the list over HTTPS. Nothing here logs a value.
package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bboxsys/platform/logger"
	"github.com/nats-io/nats.go"
)

const (
	// RotatedSubject is where the admin announces a new version of a
	// secret, in the secret's account: secrets.rotated.{name}, payload
	// {"name", "version"}.
	RotatedSubject = "secrets.rotated.>"
	// VersionFile holds the version of the files beside it.
	VersionFile = ".version"
	// PollInterval is how often the list is read when rotations cannot be
	// followed (over HTTPS).
	PollInterval = 60 * time.Second
)

// ErrNotFound is a secret that does not exist or is not granted: the admin
// answers both alike.
var ErrNotFound = errors.New("secret not found")

var (
	nameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	keyRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)
)

// ValidName reports whether name is a secret name: a DNS label.
func ValidName(name string) bool { return nameRE.MatchString(name) }

// ValidKey reports whether key is a value's key.
func ValidKey(key string) bool { return keyRE.MatchString(key) }

// API sends one request to the admin service; path is the whole path from
// /api/v1/. The implementation sets the bearer and the account.
type API interface {
	Do(ctx context.Context, method, path string, body io.Reader) (*http.Response, error)
}

// Ref is a granted secret and its current version.
type Ref struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
}

// Secret is one version of a secret with its values.
type Secret struct {
	Name      string            `json:"name"`
	Version   int               `json:"version"`
	Values    map[string]string `json:"values"`
	CreatedAt time.Time         `json:"created_at,omitzero"`
}

// Client reads the granted secrets through API and writes them under Dir.
type Client struct {
	API    API
	Dir    string
	Logger *logger.Logger

	// mu orders the writes of Sync, Update and Poll.
	mu sync.Mutex
}

func (c *Client) log() *logger.Logger {
	if c.Logger == nil {
		c.Logger = logger.NewLogger("agent", "secrets")
	}
	return c.Logger
}

// get decodes a JSON answer of a GET into out.
func (c *Client) get(ctx context.Context, path string, out any) error {
	resp, err := c.API.Do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		io.Copy(io.Discard, resp.Body)
		return ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		// The body is the admin's error document; it never carries a value,
		// but it is not read into an error either.
		io.Copy(io.Discard, resp.Body)
		return fmt.Errorf("%s answered %d", strings.SplitN(path, "?", 2)[0], resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}

// List answers the secrets the agent is granted and their current versions.
func (c *Client) List(ctx context.Context) ([]Ref, error) {
	var refs []Ref
	if err := c.get(ctx, "/api/v1/agents/me/secrets", &refs); err != nil {
		return nil, err
	}
	out := refs[:0]
	for _, r := range refs {
		if ValidName(r.Name) {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Fetch reads a version of a secret; version 0 is the current one.
func (c *Client) Fetch(ctx context.Context, name string, version int) (*Secret, error) {
	if !ValidName(name) {
		return nil, ErrNotFound
	}
	path := "/api/v1/secrets/" + url.PathEscape(name) + "/value"
	if version > 0 {
		path += "?version=" + strconv.Itoa(version)
	}
	var s Secret
	if err := c.get(ctx, path, &s); err != nil {
		return nil, err
	}
	if s.Name != name {
		return nil, fmt.Errorf("asked for secret %s, answered %s", name, s.Name)
	}
	return &s, nil
}

// Sync brings the files in step with the list: a secret whose version
// differs from its files', or whose files are still a plain directory, is
// read and written, and the link and directories of a secret no longer
// granted are removed. A nil answer means every granted secret is on disk.
func (c *Client) Sync(ctx context.Context) error {
	refs, err := c.List(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	granted := map[string]bool{}
	var errs []error
	for _, r := range refs {
		granted[r.Name] = true
		if LocalVersion(c.Dir, r.Name) == r.Version && isLink(filepath.Join(c.Dir, r.Name)) {
			continue
		}
		if err := c.updateLocked(ctx, r.Name); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.Name, err))
		}
	}
	local, err := Local(c.Dir)
	if err != nil {
		errs = append(errs, err)
	}
	for _, r := range local {
		if !granted[r.Name] {
			if err := Remove(c.Dir, r.Name); err != nil {
				errs = append(errs, err)
				continue
			}
			c.log().InfoE().Str("secret", r.Name).Msg("secret no longer granted; files removed")
		}
	}
	return errors.Join(errs...)
}

// Update writes the current version of name when its files hold an older
// one than version; version 0 reads it whatever the files hold.
func (c *Client) Update(ctx context.Context, name string, version int) error {
	if !ValidName(name) {
		return ErrNotFound
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if version > 0 && LocalVersion(c.Dir, name) >= version {
		return nil
	}
	return c.updateLocked(ctx, name)
}

func (c *Client) updateLocked(ctx context.Context, name string) error {
	s, err := c.Fetch(ctx, name, 0)
	if err != nil {
		return err
	}
	if err := Write(c.Dir, s); err != nil {
		return err
	}
	c.log().InfoE().Str("secret", name).Int("version", s.Version).Int("keys", len(s.Values)).Msg("secret written")
	return nil
}

// Follow updates a secret each time its rotation is announced on nc. It
// answers the subscription; unsubscribe it, or close nc, to stop.
func (c *Client) Follow(ctx context.Context, nc *nats.Conn) (*nats.Subscription, error) {
	return nc.Subscribe(RotatedSubject, func(m *nats.Msg) {
		var ref Ref
		if err := json.Unmarshal(m.Data, &ref); err != nil || !ValidName(ref.Name) {
			return
		}
		// A notice for another name than its subject is ignored.
		if m.Subject != "secrets.rotated."+ref.Name {
			return
		}
		// Off the connection's goroutine: the read is a request on nc.
		go func() {
			if err := c.Update(ctx, ref.Name, ref.Version); err != nil && ctx.Err() == nil {
				c.log().WarnE().Str("secret", ref.Name).Err(err).Msg("rotated secret not read")
			}
		}()
	})
}

// Poll calls Sync every interval (PollInterval when zero) until ctx ends.
func (c *Client) Poll(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = PollInterval
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := c.Sync(ctx); err != nil && ctx.Err() == nil {
				c.log().WarnE().Err(err).Msg("secrets sync failed")
			}
		}
	}
}

// Write replaces the files of s under dir: the version in full in
// .{name}.{version}, then the link {name} moved to it by a rename, then
// every other directory of name removed. Writing the version the link
// already names again changes nothing.
func Write(dir string, s *Secret) error {
	if !ValidName(s.Name) {
		return fmt.Errorf("secret name not valid")
	}
	if s.Version <= 0 {
		return fmt.Errorf("secret %s: version not valid", s.Name)
	}
	for key := range s.Values {
		if !ValidKey(key) {
			return fmt.Errorf("secret %s: a key is not valid", s.Name)
		}
	}
	if err := mkdir(dir); err != nil {
		return err
	}
	link := filepath.Join(dir, s.Name)
	target := versionDir(s.Name, s.Version)
	if cur, err := os.Readlink(link); err == nil && cur == target && LocalVersion(dir, s.Name) == s.Version {
		return nil
	}

	// The version, in full, under a temporary name.
	tmp, err := os.MkdirTemp(dir, target+".tmp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := os.Chmod(tmp, 0o700); err != nil {
		return err
	}
	for key, value := range s.Values {
		if err := writeFile(tmp, key, []byte(value)); err != nil {
			return err
		}
	}
	if err := writeFile(tmp, VersionFile, []byte(strconv.Itoa(s.Version)+"\n")); err != nil {
		return err
	}
	// A directory of this version the link does not name is a leftover.
	if err := os.RemoveAll(filepath.Join(dir, target)); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, target)); err != nil {
		return err
	}

	// The link, made under a temporary name and renamed over the old one.
	tmpLink := filepath.Join(dir, "."+s.Name+".link-"+strconv.FormatInt(time.Now().UnixNano(), 36))
	if err := os.Symlink(target, tmpLink); err != nil {
		return err
	}
	defer os.Remove(tmpLink)
	if info, err := os.Lstat(link); err == nil && info.IsDir() {
		// The layout before the link: a rename cannot put a link over a
		// directory, so the directory steps aside first and {name} is
		// missing for that moment.
		aside := filepath.Join(dir, "."+s.Name+".plain-"+strconv.FormatInt(time.Now().UnixNano(), 36))
		if err := os.Rename(link, aside); err != nil {
			return err
		}
	}
	if err := os.Rename(tmpLink, link); err != nil {
		return err
	}
	return removeOthers(dir, s.Name, target)
}

// Remove deletes the link of name and every directory of it under dir.
func Remove(dir, name string) error {
	if !ValidName(name) {
		return ErrNotFound
	}
	if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
		return err
	}
	return removeOthers(dir, name, "")
}

// versionDir is the directory name of one version of a secret. Names are
// DNS labels, so .{name}. is a prefix no other secret's entries carry.
func versionDir(name string, version int) string {
	return "." + name + "." + strconv.Itoa(version)
}

// removeOthers removes every .{name}.* entry under dir but keep.
func removeOthers(dir, name, keep string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	prefix := "." + name + "."
	var errs []error
	for _, e := range entries {
		if e.Name() == keep || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// isLink reports whether path is a symbolic link.
func isLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// mkdir makes dir with mode 0700, or sets that mode on one that exists.
func mkdir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

// writeFile writes data to dir/name through a temporary file and a rename.
func writeFile(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, name))
}

// LocalVersion is the version the files of name hold, 0 when none.
func LocalVersion(dir, name string) int {
	data, err := os.ReadFile(filepath.Join(dir, name, VersionFile))
	if err != nil {
		return 0
	}
	v, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0
	}
	return v
}

// Local lists the secrets with files under dir and their versions.
func Local(dir string) ([]Ref, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var refs []Ref
	for _, e := range entries {
		if (!e.IsDir() && e.Type()&os.ModeSymlink == 0) || !ValidName(e.Name()) {
			continue
		}
		if v := LocalVersion(dir, e.Name()); v > 0 {
			refs = append(refs, Ref{Name: e.Name(), Version: v})
		}
	}
	return refs, nil
}

// Read reads the files of name under dir; ErrNotFound when there are none.
// It reads one version's directory, so its values belong together: a swap
// moves the link before it removes the old directory, so a read that finds
// the link unchanged afterwards read a whole directory, and one that does
// not reads again.
func Read(dir, name string) (*Secret, error) {
	if !ValidName(name) {
		return nil, ErrNotFound
	}
	var err error
	for range readAttempts {
		var s *Secret
		var stable bool
		s, stable, err = readOnce(dir, name)
		if err == nil && stable {
			return s, nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if err == nil || errors.Is(err, os.ErrNotExist) {
		err = errSwapping
	}
	return nil, err
}

// readAttempts bounds the reads one Read makes while versions are being
// swapped under it.
const readAttempts = 50

var errSwapping = errors.New("secret: versions kept changing while it was read")

// readOnce reads the directory the link of name points at. stable reports
// that the link still pointed there after the read. A link or directory
// that went away during the read is an error wrapping os.ErrNotExist, so
// Read tries again; ErrNotFound means there is no secret of that name.
func readOnce(dir, name string) (*Secret, bool, error) {
	link := filepath.Join(dir, name)
	info, err := os.Lstat(link)
	if errors.Is(err, os.ErrNotExist) {
		return nil, true, ErrNotFound
	}
	if err != nil {
		return nil, false, err
	}
	sdir, target := link, ""
	if info.Mode()&os.ModeSymlink != 0 {
		if target, err = os.Readlink(link); err != nil {
			return nil, false, err
		}
		if filepath.IsAbs(target) {
			sdir = target
		} else {
			sdir = filepath.Join(dir, target)
		}
	}
	data, err := os.ReadFile(filepath.Join(sdir, VersionFile))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && target == "" {
			return nil, true, ErrNotFound
		}
		return nil, false, err
	}
	version, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || version <= 0 {
		return nil, true, ErrNotFound
	}
	entries, err := os.ReadDir(sdir)
	if err != nil {
		return nil, false, err
	}
	s := &Secret{Name: name, Version: version, Values: map[string]string{}}
	for _, e := range entries {
		if e.IsDir() || !ValidKey(e.Name()) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(sdir, e.Name()))
		if err != nil {
			return nil, false, err
		}
		s.Values[e.Name()] = string(data)
	}
	if target == "" {
		return s, true, nil
	}
	now, err := os.Readlink(link)
	if err != nil {
		return nil, false, err
	}
	return s, now == target, nil
}

// Value picks one value of s: key, or the only one when key is empty.
func (s *Secret) Value(key string) (string, error) {
	if key == "" {
		if len(s.Values) != 1 {
			keys := make([]string, 0, len(s.Values))
			for k := range s.Values {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			return "", fmt.Errorf("secret %s has keys %s; name one", s.Name, strings.Join(keys, ", "))
		}
		for _, v := range s.Values {
			return v, nil
		}
	}
	v, ok := s.Values[key]
	if !ok {
		return "", fmt.Errorf("secret %s has no key %s", s.Name, key)
	}
	return v, nil
}
