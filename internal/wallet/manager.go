package wallet

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/zenon-network/go-zenon-v1/internal/types"
)

// ErrManagerStopped is returned when opening a KeyStore on a stopped Manager.
var ErrManagerStopped = errors.New("wallet: manager is stopped")

// Manager manages a wallet directory and guards open decrypted KeyStores under sync.RWMutex (lock rank L6).
// Calling Stop() zeroizes all open KeyStores and prevents further opens.
type Manager struct {
	mu        sync.RWMutex
	dir       string
	openStore map[string]*KeyStore
	stopped   bool
}

// NewManager creates a Manager rooted at wallet directory dir.
func NewManager(dir string) *Manager {
	return &Manager{
		dir:       filepath.Clean(dir),
		openStore: make(map[string]*KeyStore),
	}
}

// Dir returns the wallet directory managed by m.
func (m *Manager) Dir() string {
	return m.dir
}

// ListKeyFiles scans the wallet directory and returns sorted paths of candidate keyfiles,
// skipping subdirectories and hidden/temp files (such as ".keyfile-*.tmp").
func (m *Manager) ListKeyFiles() ([]string, error) {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") || strings.HasSuffix(name, "~") {
			continue
		}
		paths = append(paths, filepath.Join(m.dir, name))
	}
	sort.Strings(paths)
	return paths, nil
}

func (m *Manager) resolvePath(path string) string {
	if !filepath.IsAbs(path) {
		path = filepath.Join(m.dir, path)
	}
	return filepath.Clean(path)
}

// Open reads and decrypts the keyfile at path (running Argon2id outside m.mu) and registers
// the open KeyStore in m. If path is relative, it is resolved relative to m.dir.
func (m *Manager) Open(path, password string) (*KeyStore, error) {
	if path == "" {
		return nil, ErrEmptyKeyFilePath
	}
	cleanPath := m.resolvePath(path)

	m.mu.RLock()
	stopped := m.stopped
	m.mu.RUnlock()
	if stopped {
		return nil, ErrManagerStopped
	}

	kf, err := ReadKeyFile(cleanPath)
	if err != nil {
		return nil, err
	}
	ks, err := kf.Decrypt(password)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped {
		ks.Zeroize()
		return nil, ErrManagerStopped
	}
	if old, exists := m.openStore[cleanPath]; exists {
		old.Zeroize()
	}
	m.openStore[cleanPath] = ks
	return ks, nil
}

// Get looks up an already-open KeyStore by path.
func (m *Manager) Get(path string) (*KeyStore, bool) {
	if path == "" {
		return nil, false
	}
	cleanPath := m.resolvePath(path)

	m.mu.RLock()
	defer m.mu.RUnlock()
	ks, ok := m.openStore[cleanPath]
	return ks, ok
}

// Close removes an open KeyStore and immediately zeroizes its secret bytes.
func (m *Manager) Close(path string) bool {
	if path == "" {
		return false
	}
	cleanPath := m.resolvePath(path)

	m.mu.Lock()
	defer m.mu.Unlock()
	ks, ok := m.openStore[cleanPath]
	if !ok {
		return false
	}
	delete(m.openStore, cleanPath)
	ks.Zeroize()
	return true
}

// FindAddress searches all currently open KeyStores (up to MaxSearchIndex = 128 per KeyStore)
// in deterministic sorted path order and returns the matching KeyPair, keyfile path, and derivation index.
func (m *Manager) FindAddress(addr types.Address) (*KeyPair, string, uint32, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	paths := make([]string, 0, len(m.openStore))
	for p := range m.openStore {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	for _, p := range paths {
		kp, idx, err := m.openStore[p].FindAddress(addr, MaxSearchIndex)
		if err == nil {
			return kp, p, idx, nil
		}
	}
	return nil, "", 0, ErrAddressNotFound
}

// Stop zeroizes every open KeyStore and marks the Manager stopped. Safe to call multiple times.
func (m *Manager) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopped = true
	for path, ks := range m.openStore {
		ks.Zeroize()
		delete(m.openStore, path)
	}
}
