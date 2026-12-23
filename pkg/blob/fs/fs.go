// Package fs is a blob.Store backed by a local directory. It suits single-node
// installs; writes are atomic (temporary file plus rename) and every path is
// resolved through os.Root, so keys cannot escape the directory.
package fs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"sync"

	"opendustpan.org/opendustpan/pkg/blob"
)

const (
	dirPerm     = 0o750
	filePerm    = 0o640
	tmpDir      = ".tmp"
	tmpNameSize = 16
)

// errPing reports that the blob directory does not answer. It holds no
// credential and no path, so callers can log it.
var errPing = errors.New("ping blob store: store not reachable")

// errNotDir reports that the name of the directory of a key is not a
// directory.
var errNotDir = errors.New("not a directory")

// Store is a blob.Store rooted at a local directory.
type Store struct {
	root *os.Root
	// prune orders the prune of empty directories after the directory
	// steps of each Put of this Store. A Put holds it for reading from the
	// MkdirAll of the directory of its key until its link lands, so the
	// prune of a Delete never removes that directory in the window. Puts do
	// not wait for each other.
	prune sync.RWMutex
	hooks hooks
}

// hooks are the points inside a Put or a ListPage at which a test runs its own
// code, for example a Delete, to make a race occur in a known order. Outside
// tests each hook is nil and does nothing.
type hooks struct {
	listStep     func(step, name string)
	afterMakeDir func()
	afterOpenDir func()
	afterLink    func()
	syncedDir    func(fs.FileInfo)
}

// run calls f when f is not nil.
func run(f func()) {
	if f != nil {
		f()
	}
}

// The steps of a ListPage that a test can stop at: before it opens a
// directory, and before it reads the open directory.
const (
	stepOpen = "open"
	stepRead = "read"
)

var _ blob.Store = (*Store)(nil)

// Open returns a Store rooted at dir, creating the directory if needed.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return nil, fmt.Errorf("create blob directory: %w", err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open blob directory: %w", err)
	}

	if err := root.MkdirAll(tmpDir, dirPerm); err != nil {
		return nil, errors.Join(fmt.Errorf("create temporary directory: %w", err), root.Close())
	}

	return &Store{
		root:  root,
		prune: sync.RWMutex{},
		hooks: hooks{listStep: nil, afterMakeDir: nil, afterOpenDir: nil, afterLink: nil, syncedDir: nil},
	}, nil
}

// Close releases the directory handle.
func (s *Store) Close() error {
	if err := s.root.Close(); err != nil {
		return fmt.Errorf("close blob directory: %w", err)
	}

	return nil
}

// Put writes r to a temporary file, makes the directory of key and links the
// file to key. It returns
// blob.ErrExists when the key already holds an object.
func (s *Store) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("put %s: %w", key, err)
	}

	tmp, err := tempName()
	if err != nil {
		return fmt.Errorf("put %s: %w", key, err)
	}

	if err := s.writeFile(tmp, r); err != nil {
		return errors.Join(fmt.Errorf("put %s: %w", key, err), s.removeIfExists(tmp))
	}

	d, linkErr := s.linkKey(tmp, key.String())
	if linkErr != nil {
		cleanup := s.removeIfExists(tmp)
		if errors.Is(linkErr, fs.ErrExist) {
			return errors.Join(fmt.Errorf("put %s: %w", key, blob.ErrExists), cleanup)
		}

		return errors.Join(fmt.Errorf("put %s: %w", key, linkErr), cleanup)
	}

	run(s.hooks.afterLink)

	// The link is durable only after the directory entry reaches the disk,
	// so sync the parent directory before removing the temporary name.
	if err := s.syncLinked(path.Dir(key.String()), d); err != nil {
		return errors.Join(
			fmt.Errorf("put %s: %w", key, err),
			s.removeIfExists(key.String()),
			s.removeIfExists(tmp),
		)
	}

	if err := s.removeIfExists(tmp); err != nil {
		return fmt.Errorf("put %s: %w", key, err)
	}

	return nil
}

// Get opens the object under key.
func (s *Store) Get(ctx context.Context, key blob.Key) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("get %s: %w", key, err)
	}

	f, err := s.root.Open(key.String())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("get %s: %w", key, blob.ErrNotFound)
	}

	if err != nil {
		return nil, fmt.Errorf("get %s: %w", key, err)
	}

	return f, nil
}

// Delete removes the object under key, then each parent directory of the
// key that is now empty, up to the root. A directory that still holds an
// entry stays. Without the second step, each delete of the last key under a
// directory leaves an empty tree behind, for example the temporary keys of a
// restore.
func (s *Store) Delete(ctx context.Context, key blob.Key) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("delete %s: %w", key, err)
	}

	if key.String() == tmpDir {
		return nil // The name of the temporary directory never holds an object, and the store needs the directory.
	}

	if err := s.removeIfExists(key.String()); err != nil {
		return fmt.Errorf("delete %s: %w", key, err)
	}

	s.pruneEmptyParents(path.Dir(key.String()))

	return nil
}

// ListPage implements blob.Store: one page of the objects under the prefix,
// ordered by key, with their modification times in UTC. A prefix that names
// no directory yields an empty page. The temporary directory never lists:
// in-flight uploads stay invisible until their link lands.
//
// The adapter walks the tree in the byte order of the keys and stops after
// Limit objects past After. A directory is read and sorted as a whole, but a
// directory that sorts wholly before After is not read, and no directory
// after the page is read. It stats only the files that it lists.
//
// A Delete can remove a file or an empty directory while the walk runs. Such a
// name counts as empty. Each other error fails the list, also when the storage
// itself is gone.
func (s *Store) ListPage(ctx context.Context, req blob.PageRequest) (blob.Page, error) {
	if err := req.Validate(); err != nil {
		return blob.Page{}, fmt.Errorf("list %s: %w", req.Prefix, err)
	}

	if err := ctx.Err(); err != nil {
		return blob.Page{}, fmt.Errorf("list %s: %w", req.Prefix, err)
	}

	dir := strings.TrimSuffix(req.Prefix, "/")
	if dir == "" {
		dir = "."
	}

	info, err := s.root.Stat(dir)
	if s.removed(err) {
		return blob.Page{Objects: nil, Next: ""}, nil
	}

	if err != nil {
		return blob.Page{}, fmt.Errorf("list %s: %w", req.Prefix, err)
	}

	if !info.IsDir() {
		// A prefix that names a file lists just it; anything else
		// yields an empty page.
		if key, keyErr := blob.ParseKey(dir); keyErr == nil {
			one := []blob.Object{{ModifiedAt: info.ModTime().UTC(), Key: key}}

			return blob.PageOf(one, req), nil
		}

		return blob.Page{Objects: nil, Next: ""}, nil
	}

	// One object more than the limit shows whether the store holds more.
	w := &pageWalk{after: req.After.String(), max: req.Limit + 1, out: nil}

	if err := s.descend(ctx, dir, w); err != nil {
		return blob.Page{}, err
	}

	page := blob.Page{Objects: w.out, Next: ""}

	if len(w.out) > req.Limit {
		page.Objects = w.out[:req.Limit]
		page.Next = w.out[req.Limit-1].Key
	}

	return page, nil
}

// Ping reports whether the directory exists and accepts writes. It writes a
// temporary file and removes it, so no file is left behind.
func (s *Store) Ping(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("ping blob store: %w", err)
	}

	name, err := tempName()
	if err != nil {
		return errPing
	}

	f, err := s.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, filePerm)
	if err != nil {
		return errPing
	}

	closeErr := f.Close()
	removeErr := s.removeIfExists(name)

	if closeErr != nil || removeErr != nil {
		return errPing
	}

	return nil
}

// pageWalk is the state of one ListPage: the key to start after, the count of
// objects at which the walk stops, and the objects so far.
type pageWalk struct {
	after string
	out   []blob.Object
	max   int
}

// full reports whether the walk holds all the objects that it needs.
func (w *pageWalk) full() bool { return len(w.out) >= w.max }

// descend adds the objects under dir to w in the byte order of their keys,
// and stops when w is full. The entries of a directory sort by the key text:
// a file by its name and a directory by its name and a slash, so "a-c" comes
// before "a/b".
func (s *Store) descend(ctx context.Context, dir string, w *pageWalk) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("list %s: %w", dir, err)
	}

	entries, err := s.readDirEntries(dir)
	if err != nil {
		return err
	}

	slices.SortFunc(entries, func(a, b fs.DirEntry) int {
		return strings.Compare(entrySortName(a), entrySortName(b))
	})

	for _, entry := range entries {
		if w.full() {
			return nil
		}

		if err := s.listEntry(ctx, dir, entry, w); err != nil {
			return err
		}
	}

	return nil
}

// entrySortName returns the text that orders entry among the entries of its
// directory: the keys below a directory all start with its name and a slash.
func entrySortName(entry fs.DirEntry) string {
	if entry.IsDir() {
		return entry.Name() + "/"
	}

	return entry.Name()
}

// removed reports whether err means that a Delete removed a directory of the
// store. A Delete removes only an empty directory, so a list loses no object
// that stays. When the whole storage is gone, each name is missing too, and an
// empty list would hide the loss. Open makes the temporary directory and no
// Delete removes it, so without it the error stays an error.
func (s *Store) removed(err error) bool {
	if !errors.Is(err, fs.ErrNotExist) {
		return false
	}

	_, statErr := s.root.Stat(tmpDir)

	return statErr == nil
}

// atListStep calls the hook of a test with the step and the name of the
// directory.
func (s *Store) atListStep(step, name string) {
	if s.hooks.listStep != nil {
		s.hooks.listStep(step, name)
	}
}

// readDirEntries returns the entries of dir. A directory that a Delete removed
// in the meantime has no entries. The read of a directory below an os.Root
// reads the facts of each file too, and leaves out a file that a Delete just
// removed, so entry.Info never meets a missing file.
func (s *Store) readDirEntries(dir string) ([]fs.DirEntry, error) {
	s.atListStep(stepOpen, dir)

	f, err := s.root.Open(dir)
	if s.removed(err) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("list %s: %w", dir, err)
	}

	s.atListStep(stepRead, dir)

	entries, err := f.ReadDir(-1)
	closeErr := f.Close()

	if s.removed(err) {
		entries, err = nil, nil
	}

	if err != nil {
		return nil, errors.Join(fmt.Errorf("list %s: %w", dir, err), closeErr)
	}

	if closeErr != nil {
		return nil, fmt.Errorf("list %s: %w", dir, closeErr)
	}

	return entries, nil
}

// listEntry adds entry to w, descending into directories. A directory whose
// keys all sort at or before the key to start after is not read. The
// temporary directory never lists: in-flight uploads stay invisible until
// their link lands.
func (s *Store) listEntry(ctx context.Context, dir string, entry fs.DirEntry, w *pageWalk) error {
	name := path.Join(dir, entry.Name())

	if entry.IsDir() {
		if name == tmpDir {
			return nil
		}

		sub := name + "/"
		if w.after != "" && sub < w.after && !strings.HasPrefix(w.after, sub) {
			return nil
		}

		return s.descend(ctx, name, w)
	}

	if w.after != "" && name <= w.after {
		return nil
	}

	key, keyErr := blob.ParseKey(name)
	if keyErr == nil {
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("list %s: %w", dir, err)
		}

		w.out = append(w.out, blob.Object{ModifiedAt: info.ModTime().UTC(), Key: key})
	}

	return nil
}

func (s *Store) writeFile(name string, r io.Reader) error {
	f, err := s.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, filePerm)
	if err != nil {
		return fmt.Errorf("create temporary file: %w", err)
	}

	if _, err := io.Copy(f, r); err != nil {
		return errors.Join(fmt.Errorf("write temporary file: %w", err), f.Close())
	}

	if err := f.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync temporary file: %w", err), f.Close())
	}

	if err := f.Close(); err != nil {
		return fmt.Errorf("close temporary file: %w", err)
	}

	return nil
}

func (s *Store) removeIfExists(name string) error {
	err := s.root.Remove(name)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	return fmt.Errorf("remove %s: %w", name, err)
}

// syncLinked fsyncs the directory of a key that linkKey linked, through the
// handle d that linkKey opened before the link, and closes d. A Delete of the
// key can remove the directory after the link, so the sync never opens the
// directory by its name first. When the directory at the name dir is no
// longer the directory of d, a Delete removed the directory of d and a Put
// made it again: the link can be in the new directory, so syncLinked syncs
// that directory too.
func (s *Store) syncLinked(dir string, d *os.File) error {
	syncErr := d.Sync()
	held, statErr := d.Stat()
	closeErr := d.Close()

	if err := errors.Join(syncErr, statErr, closeErr); err != nil {
		return fmt.Errorf("sync directory: %w", err)
	}

	s.noteSynced(held)

	current, err := s.root.Lstat(dir)
	if err == nil && os.SameFile(held, current) {
		return nil
	}

	return s.syncDir(dir)
}

// syncDir fsyncs the directory dir by its name. dir is "." for the root
// itself. A missing directory is not an error: a directory leaves its name
// only when a Delete removes it, and that occurs only when it is empty, so
// the link that the caller made was deleted and nothing of it is left to
// sync.
func (s *Store) syncDir(dir string) error {
	f, err := s.root.Open(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("open directory: %w", err)
	}

	syncErr := f.Sync()
	info, statErr := f.Stat()
	closeErr := f.Close()

	if syncErr != nil {
		return errors.Join(fmt.Errorf("sync directory: %w", syncErr), closeErr)
	}

	if closeErr != nil {
		return fmt.Errorf("close directory: %w", closeErr)
	}

	if statErr == nil {
		s.noteSynced(info)
	}

	return nil
}

// noteSynced tells the test hook, when one is set, which directory a Put
// synced.
func (s *Store) noteSynced(info fs.FileInfo) {
	if s.hooks.syncedDir != nil {
		s.hooks.syncedDir(info)
	}
}

func tempName() (string, error) {
	b := make([]byte, tmpNameSize)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate temporary name: %w", err)
	}

	return path.Join(tmpDir, hex.EncodeToString(b)), nil
}

// pruneEmptyParents removes dir and each parent of it while the directory is
// empty, and stops at the first directory that is not empty, that is gone,
// or that cannot be removed. It never removes the root or the temporary
// directory. It waits for each Put of this Store that is between the
// MkdirAll of its directory and its link. It is best effort: an empty
// directory that stays holds no object.
func (s *Store) pruneEmptyParents(dir string) {
	s.prune.Lock()
	defer s.prune.Unlock()

	for dir != "." && dir != "/" && dir != "" {
		// The temporary directory holds the uploads in flight, and Put
		// expects it to exist. The prune never removes it, also when a key
		// names it.
		if dir == tmpDir || strings.HasPrefix(dir, tmpDir+"/") {
			return
		}

		// Remove refuses a directory that is not empty, so a directory that
		// holds an object or another directory stays.
		if err := s.root.Remove(dir); err != nil {
			return
		}

		dir = path.Dir(dir)
	}
}

// linkAttempts bounds the tries of one Put to make the directory of its key,
// open it and link the file: a Delete can remove an empty directory of the
// key at any time before the link.
const linkAttempts = 32

// linkKey makes the directory of name, opens it and links the temporary file
// tmp to name. It returns the open directory, which the caller syncs and
// closes. The handle stays valid when a Delete removes the directory after
// the link, so the sync needs no second open by name. The prune of a Delete
// of this Store waits until the link lands. When a directory of name is gone
// at the MkdirAll, at the open or at the link, another Store or another
// process on the same directory removed it: linkKey tries again, at most
// linkAttempts times.
func (s *Store) linkKey(tmp, name string) (*os.File, error) {
	// Defense in depth: the tries below also recover from a directory that
	// a prune removed; this lock stays so that a Delete of this Store can
	// never remove the directory in the window, also when every try fails.
	s.prune.RLock()
	defer s.prune.RUnlock()

	dir := path.Dir(name)

	var err error

	for range linkAttempts {
		var (
			d     *os.File
			again bool
		)

		d, again, err = s.linkOnce(tmp, name, dir)
		if !again {
			return d, err
		}
	}

	return nil, fmt.Errorf("link after %d tries: %w", linkAttempts, err)
}

// linkOnce is one try of linkKey. It reports again when a directory of name
// was gone at the MkdirAll, at the open or at the link.
func (s *Store) linkOnce(tmp, name, dir string) (*os.File, bool, error) {
	again, err := s.makeDir(dir)
	if again || err != nil {
		return nil, again, err
	}

	run(s.hooks.afterMakeDir)

	d, again, err := s.openDir(dir)
	if again || err != nil {
		return nil, again, err
	}

	run(s.hooks.afterOpenDir)

	err = s.root.Link(tmp, name)
	if err == nil {
		return d, false, nil
	}

	if errors.Is(err, fs.ErrExist) && s.sameFile(tmp, name) {
		// A link of an earlier try landed although it reported a missing
		// directory: the key holds this file, so the Put succeeded. On the
		// first try the key never holds the file, because the name of the
		// temporary file is new.
		return d, false, nil
	}

	if closeErr := d.Close(); closeErr != nil {
		return nil, false, errors.Join(fmt.Errorf("link: %w", err), fmt.Errorf("close directory: %w", closeErr))
	}

	return nil, errors.Is(err, fs.ErrNotExist), fmt.Errorf("link: %w", err)
}

// openDir opens the directory dir of a key. It reports again when the
// directory is missing: a Delete removed it after the MkdirAll. It refuses a
// name that is not a directory.
func (s *Store) openDir(dir string) (*os.File, bool, error) {
	d, err := s.root.Open(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, true, fmt.Errorf("open directory: %w", err)
	}

	if err != nil {
		return nil, false, fmt.Errorf("open directory: %w", err)
	}

	// Defense in depth: the link refuses a path through a file too; this
	// check stays so that the sync never runs on a handle that is not the
	// directory of the key.
	info, err := d.Stat()
	if err == nil && !info.IsDir() {
		err = errNotDir
	}

	if err != nil {
		return nil, false, errors.Join(fmt.Errorf("open directory: %w", err), d.Close())
	}

	return d, false, nil
}

// makeDir makes the directory dir of a key. It reports again when a Delete
// removed a directory of dir while MkdirAll made it: MkdirAll then reports
// the directory as missing, or as existing and then gone. A file in the path
// of dir never goes away, so that error returns with again false.
func (s *Store) makeDir(dir string) (bool, error) {
	if dir == "." {
		return false, nil
	}

	err := s.root.MkdirAll(dir, dirPerm)
	if err == nil {
		return false, nil
	}

	again := errors.Is(err, fs.ErrNotExist) || (errors.Is(err, fs.ErrExist) && !s.holdsFile(dir))

	return again, fmt.Errorf("make directory: %w", err)
}

// holdsFile reports whether a file that is not a directory is at name or at
// one of its parents, so a MkdirAll of name can never succeed. A failed read
// reports false.
func (s *Store) holdsFile(name string) bool {
	for ; name != "." && name != "/" && name != ""; name = path.Dir(name) {
		if info, err := s.root.Lstat(name); err == nil && !info.IsDir() {
			return true
		}
	}

	return false
}

// sameFile reports whether the names a and b are the same file. A failed
// read of either name reports false.
func (s *Store) sameFile(a, b string) bool {
	ai, aErr := s.root.Lstat(a)
	bi, bErr := s.root.Lstat(b)

	return aErr == nil && bErr == nil && os.SameFile(ai, bi)
}
