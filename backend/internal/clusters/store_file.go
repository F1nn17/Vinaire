package clusters

// The registry and documents in an encrypted file under VINAIRE_DATA_DIR.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// FileStore persists to <dir>/clusters.enc (mode 0600, directory 0700),
// sealed with a key from envKey (CLUSTER_STORE_KEY) or, absent that, a
// randomly generated <dir>/store.key (0600) — comparable to an SSH private key
// sitting in ~/.ssh.
type FileStore struct {
	dir    string
	cipher *Cipher
	mu     sync.Mutex // UpdateList / UpdateDoc: one process, so one lock is the whole of "atomic"
}

// NewFileStore opens (creating if needed) the data directory.
func NewFileStore(dir, envKey string, previous ...string) (*FileStore, error) {
	return NewFileStoreOpts(context.Background(), dir, StoreOptions{EnvKey: envKey, Previous: previous})
}

// NewFileStoreOpts is NewFileStore with a key provider (Roadmap Phase 49): the key file
// then holds only the wrapped key.
func NewFileStoreOpts(ctx context.Context, dir string, opts StoreOptions) (*FileStore, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	var key []byte
	var err error
	switch {
	case opts.EnvKey != "" && opts.Provider != nil:
		return nil, errors.New("CLUSTER_STORE_KEY and KEY_PROVIDER are both set — use one: the key from the environment, or a key provider")
	case opts.EnvKey != "":
		key, err = ParseKey(opts.EnvKey)
	default:
		key, err = resolveDataKey(ctx, fileKeyBackend{dir}, opts.Provider, opts.Rewrap)
	}
	if err != nil {
		return nil, err
	}
	prev, err := ParseKeys(strings.Join(opts.Previous, ","))
	if err != nil {
		return nil, err
	}
	c, err := NewCipher(key, prev...)
	if err != nil {
		return nil, err
	}
	return &FileStore{dir: dir, cipher: c}, nil
}

func (f *FileStore) Kind() string { return "file" }

func (f *FileStore) Encrypted() bool { return true }

func (f *FileStore) Load(ctx context.Context) ([]StoredCluster, error) {
	data, err := os.ReadFile(filepath.Join(f.dir, fileStoreName))
	if errors.Is(err, os.ErrNotExist) {
		return []StoredCluster{}, nil
	}
	if err != nil {
		return nil, err
	}
	list, reseal, err := unmarshalList(f.cipher, data)
	if err == nil && reseal && len(list) > 0 {
		if serr := f.Save(ctx, list); serr != nil {
			slog.Warn("cluster store: couldn't re-encrypt the registry with the current key", "error", serr)
		} else {
			slog.Info("cluster store: re-encrypted the registry with the current key")
		}
	}
	return list, err
}

// UpdateList: see SecretStore.UpdateList. A file belongs to one process, so a mutex is enough.
func (f *FileStore) UpdateList(ctx context.Context, fn func([]StoredCluster) ([]StoredCluster, error)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	list, err := f.Load(ctx)
	if err != nil {
		return err
	}
	next, err := fn(list)
	if err != nil {
		return err
	}
	return f.Save(ctx, next)
}

// UpdateDoc: see SecretStore.UpdateDoc.
func (f *FileStore) UpdateDoc(ctx context.Context, name string, fn func(plain []byte) ([]byte, bool, error)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	plain, err := f.LoadDoc(ctx, name)
	if err != nil {
		return err
	}
	next, write, err := fn(plain)
	if err != nil || !write {
		return err
	}
	return f.SaveDoc(ctx, name, next)
}

// Save writes atomically (temp file + rename) so a crash never leaves a
// half-written registry.
func (f *FileStore) Save(_ context.Context, list []StoredCluster) error {
	data, err := marshalList(f.cipher, list)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(f.dir, fileStoreName+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil && !errors.Is(err, os.ErrPermission) {
		// Windows has no POSIX modes; ignore there, enforce everywhere else.
		slog.Debug("cluster store: chmod not supported", "error", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(f.dir, fileStoreName))
}

// LoadDoc / SaveDoc: a document is <dir>/<name>.enc, sealed like clusters.enc.
func (f *FileStore) LoadDoc(ctx context.Context, name string) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(f.dir, name+".enc")) // #nosec G304 -- a fixed document name inside the data directory
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	plain, reseal, err := openDoc(f.cipher, data, "doc-"+name)
	if err == nil && reseal && len(plain) > 0 {
		if serr := f.SaveDoc(ctx, name, plain); serr != nil {
			slog.Warn("cluster store: couldn't re-encrypt a document with the current key", "document", name, "error", serr)
		}
	}
	return plain, err
}

func (f *FileStore) SaveDoc(_ context.Context, name string, plain []byte) error {
	tmp, err := os.CreateTemp(f.dir, name+".enc.tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil && !errors.Is(err, os.ErrPermission) {
		slog.Debug("doc store: chmod not supported", "error", err)
	}
	if _, err := tmp.Write(f.cipher.SealFor(plain, "doc-"+name)); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(f.dir, name+".enc"))
}

// SessionSealer: see SecretStore.SessionSealer.
func (s *FileStore) SessionSealer() (*Cipher, bool) { return s.cipher, s.cipher != nil }
