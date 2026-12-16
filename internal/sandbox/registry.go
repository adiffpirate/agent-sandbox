package sandbox

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/adiffpirate/agent-sandbox/internal/fsutil"
)

const (
	registryFile = "sandboxes.json"
	slotCount    = 10
)

// Registry errors, safe to check with errors.Is.
var (
	ErrNameTaken = errors.New("sandbox name is already in use")
	ErrNoSlots   = errors.New("no free port slots (at most 10 sandboxes)")
	ErrNotFound  = errors.New("sandbox not found")
	ErrBadName   = errors.New("invalid sandbox name: use 1-40 lowercase/uppercase letters, digits, spaces or hyphens")

	slugPattern       = regexp.MustCompile(`^[a-z0-9]([a-z0-9 -]{0,38}[a-z0-9])?$`)
	whitespacePattern = regexp.MustCompile(`\s+`)
)

// Sandbox is one registered sandbox and its stable identity.
type Sandbox struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Folder   string   `json:"folder"`
	Slot     int      `json:"slot"`
	Ports    Ports    `json:"ports"`
	Settings Settings `json:"settings"`
	Created  string   `json:"created"`
}

// Registry is the sandboxes.json store. It is safe for concurrent use.
type Registry struct {
	path      string
	mu        sync.Mutex
	sandboxes map[string]*Sandbox
	slugs     map[string]string // slug -> id, derived from sandboxes
}

// Open reads the registry at <stateDir>/sandboxes.json; a missing file yields
// an empty registry.
func Open(stateDir string) (*Registry, error) {
	r := &Registry{
		path:      filepath.Join(stateDir, registryFile),
		sandboxes: make(map[string]*Sandbox),
		slugs:     make(map[string]string),
	}
	data, err := os.ReadFile(r.path)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read sandbox registry: %w", err)
	}
	if err := json.Unmarshal(data, &r.sandboxes); err != nil {
		return nil, fmt.Errorf("parse sandbox registry: %w", err)
	}
	if r.sandboxes == nil {
		r.sandboxes = make(map[string]*Sandbox)
	}
	for id, sb := range r.sandboxes {
		if sb == nil {
			delete(r.sandboxes, id)
			continue
		}
		slug, err := slugFor(sb.Name)
		if err != nil {
			return nil, fmt.Errorf("sandbox %s: %w", id, err)
		}
		if owner, taken := r.slugs[slug]; taken && owner != id {
			return nil, fmt.Errorf("sandbox registry has duplicate name %q for %s and %s", slug, owner, id)
		}
		r.slugs[slug] = id
	}
	return r, nil
}

// Create validates a name, allocates the lowest free slot, and persists the
// new sandbox. The name is stored as typed after validation.
func (r *Registry) Create(name, folder string, s Settings) (*Sandbox, error) {
	slug, err := slugFor(name)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, taken := r.slugs[slug]; taken {
		return nil, ErrNameTaken
	}
	id, err := r.newID(slug)
	if err != nil {
		return nil, err
	}
	slot, ok := r.freeSlot()
	if !ok {
		return nil, ErrNoSlots
	}
	sb := &Sandbox{
		ID:       id,
		Name:     name,
		Folder:   folder,
		Slot:     slot,
		Ports:    PortsForSlot(slot),
		Settings: cloneSettings(s),
		Created:  time.Now().UTC().Format(time.RFC3339),
	}
	previous := r.snapshot()
	r.sandboxes[id] = sb
	r.slugs[slug] = id
	if err := r.save(); err != nil {
		r.restore(previous)
		return nil, fmt.Errorf("save sandbox registry: %w", err)
	}
	return cloneSandbox(sb), nil
}

// Get returns a copy of the sandbox with the given id.
func (r *Registry) Get(id string) (*Sandbox, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sb, ok := r.sandboxes[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneSandbox(sb), nil
}

// List returns copies of all sandboxes, ordered by slot.
func (r *Registry) List() []*Sandbox {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*Sandbox, 0, len(r.sandboxes))
	for _, sb := range r.sandboxes {
		out = append(out, cloneSandbox(sb))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Slot != out[j].Slot {
			return out[i].Slot < out[j].Slot
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Update replaces a registered sandbox (identified by its ID) and persists
// the registry. A renamed sandbox must not collide with another name.
func (r *Registry) Update(sb *Sandbox) error {
	if sb == nil {
		return ErrNotFound
	}
	slug, err := slugFor(sb.Name)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	old, ok := r.sandboxes[sb.ID]
	if !ok {
		return ErrNotFound
	}
	if owner, taken := r.slugs[slug]; taken && owner != sb.ID {
		return ErrNameTaken
	}
	previous := r.snapshot()
	if oldSlug, err := slugFor(old.Name); err == nil && oldSlug != slug {
		delete(r.slugs, oldSlug)
	}
	updated := cloneSandbox(sb)
	r.sandboxes[sb.ID] = updated
	r.slugs[slug] = sb.ID
	if err := r.save(); err != nil {
		r.restore(previous)
		return fmt.Errorf("save sandbox registry: %w", err)
	}
	return nil
}

// Remove deletes a sandbox and persists the registry.
func (r *Registry) Remove(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	sb, ok := r.sandboxes[id]
	if !ok {
		return ErrNotFound
	}
	previous := r.snapshot()
	delete(r.sandboxes, id)
	if slug, err := slugFor(sb.Name); err == nil && r.slugs[slug] == id {
		delete(r.slugs, slug)
	}
	if err := r.save(); err != nil {
		r.restore(previous)
		return fmt.Errorf("save sandbox registry: %w", err)
	}
	return nil
}

// Close flushes the registry. Every mutation already persists immediately, so
// this is a no-op apart from ensuring the store exists.
func (r *Registry) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.save()
}

// slugFor validates a user-supplied name and returns its slug.
func slugFor(name string) (string, error) {
	if name == "" || name != strings.TrimSpace(name) || utf8.RuneCountInString(name) > 40 {
		return "", ErrBadName
	}
	slug := whitespacePattern.ReplaceAllString(strings.ToLower(name), "-")
	if !slugPattern.MatchString(slug) {
		return "", ErrBadName
	}
	return slug, nil
}

func (r *Registry) freeSlot() (int, bool) {
	used := make(map[int]bool, len(r.sandboxes))
	for _, sb := range r.sandboxes {
		used[sb.Slot] = true
	}
	for slot := 0; slot < slotCount; slot++ {
		if !used[slot] {
			return slot, true
		}
	}
	return 0, false
}

func (r *Registry) newID(slug string) (string, error) {
	for attempt := 0; attempt < 16; attempt++ {
		b := make([]byte, 3)
		if _, err := rand.Read(b); err != nil {
			return "", fmt.Errorf("generate sandbox id: %w", err)
		}
		id := slug + "-" + hex.EncodeToString(b)
		if _, exists := r.sandboxes[id]; !exists {
			return id, nil
		}
	}
	return "", errors.New("could not allocate a unique sandbox id")
}

func (r *Registry) save() error {
	data, err := json.MarshalIndent(r.sandboxes, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return fsutil.WriteFileAtomic(r.path, data, 0600)
}

type registrySnapshot struct {
	sandboxes map[string]*Sandbox
	slugs     map[string]string
}

func (r *Registry) snapshot() registrySnapshot {
	s := registrySnapshot{
		sandboxes: make(map[string]*Sandbox, len(r.sandboxes)),
		slugs:     make(map[string]string, len(r.slugs)),
	}
	for id, sb := range r.sandboxes {
		s.sandboxes[id] = sb
	}
	for slug, id := range r.slugs {
		s.slugs[slug] = id
	}
	return s
}

func (r *Registry) restore(s registrySnapshot) {
	r.sandboxes = s.sandboxes
	r.slugs = s.slugs
}

func cloneSandbox(sb *Sandbox) *Sandbox {
	if sb == nil {
		return nil
	}
	c := *sb
	c.Settings = cloneSettings(sb.Settings)
	return &c
}

func cloneSettings(s Settings) Settings {
	c := s
	c.Domains = append([]string(nil), s.Domains...)
	c.Forwards = append([]int(nil), s.Forwards...)
	if s.Addons != nil {
		c.Addons = make(map[string]Addon, len(s.Addons))
		for name, addon := range s.Addons {
			addon.Images = append([]string(nil), addon.Images...)
			c.Addons[name] = addon
		}
	}
	return c
}
